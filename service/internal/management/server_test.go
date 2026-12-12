package management

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v3"
	"github.com/golang-jwt/jwt/v5"
	errs "github.com/netcracker/qubership-core-lib-go-error-handling/v3/errors"
	"github.com/netcracker/qubership-core-lib-go/v3/context-propagation/baseproviders/xrequestid"
	"github.com/netcracker/qubership-core-lib-go/v3/context-propagation/ctxmanager"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The app is the platform's, and the platform brings middleware of its own:
// context propagation that already puts an X-Request-Id on the response, a
// security middleware, and an error handler for whatever a route did not
// answer. These tests pin what that adds up to at the edge.

// Propagation adds the header, this API has the last word on it. Two values
// would leave a client and an operator quoting different ids for one call.
func TestApp_answersWithExactlyOneRequestID(t *testing.T) {
	h := newTestAPI(t)

	recorder := h.callWith(t, http.MethodGet, BasePath+"/domains", listedCaller, nil, func(request *http.Request) {
		request.Header.Set(RequestIDHeader, "trace-42")
	})

	require.Equal(t, http.StatusOK, recorder.Code, "body: %s", recorder.Body.String())
	assert.Equal(t, []string{"trace-42"}, recorder.Header().Values(RequestIDHeader))
}

func TestApp_generatesOneRequestIDWhenTheCallerSendsNone(t *testing.T) {
	h := newTestAPI(t)
	recorder := h.call(t, http.MethodGet, BasePath+"/domains", listedCaller, nil)

	values := recorder.Header().Values(RequestIDHeader)
	require.Len(t, values, 1)
	assert.Regexp(t, requestIDPattern, values[0])
}

// A path outside the API is answered in the same envelope as everything else,
// not with the router's plain-text default.
func TestApp_answersAnUnknownPathInTheSameShape(t *testing.T) {
	h := newTestAPI(t)

	request := httptest.NewRequest(http.MethodGet, "/nothing-here", strings.NewReader(""))
	body := requireError(t, h.send(t, request), http.StatusNotFound, CodeNotFound)

	assert.Equal(t, "NC.TMFErrorResponse.v1.0", body.Type)
}

// The error catalog reaches the wire through the platform's TMF envelope, so a
// client parses the same body here as from any other service of the platform.
func TestApp_answersInTheTmfEnvelope(t *testing.T) {
	h := newTestAPI(t)

	body := requireError(t, h.call(t, http.MethodGet, BasePath+"/domains/gateway.typo/rules",
		listedCaller, nil), http.StatusNotFound, CodeNotFound)

	assert.Equal(t, "NC.TMFErrorResponse.v1.0", body.Type)
	assert.Equal(t, "404", body.Status)
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, body.ID,
		"every instance carries its own id, a UUID")
	assert.Contains(t, body.Message, "gateway.typo")
}

// The security middleware is registered globally, once; a second app must not
// trip over the registration the first one made.
func TestNewApp_isBuildableTwiceInOneProcess(t *testing.T) {
	first := newTestAPI(t)
	second := newTestAPI(t)

	assert.Equal(t, http.StatusOK,
		first.call(t, http.MethodGet, BasePath+"/domains", listedCaller, nil).Code, "the app built first")
	assert.Equal(t, http.StatusOK,
		second.call(t, http.MethodGet, BasePath+"/domains", listedCaller, nil).Code, "the app built second")
}

// fasthttp cuts an oversized body before any handler runs, so this is two
// facts: the limit is the one this package documents rather than fiber's 4 MiB
// default, and what the cut produces is answered as a bad request, which
// TestApp_answersAnOversizedBodyWithARequestID holds. Under the
// platform's default handler it would be RLS-0500, telling a client branching
// on codes that the server broke when its request was simply too large.
func TestApp_boundsTheRequestBodyAtItsOwnLimit(t *testing.T) {
	h := newTestAPI(t)
	assert.Equal(t, maxRequestBody, h.app.Config().BodyLimit,
		"the guard in decodeJSON runs after the body is in memory; this is the limit")
}

func TestWithRequestID_stopsBeforeLaterMiddlewareOnReadFailures(t *testing.T) {
	ctxmanager.Register([]ctxmanager.ContextProvider{xrequestid.XRequestIdProvider{}})

	tests := []struct {
		name, id              string
		readFailure, wantNext bool
		wantStatus            int
	}{
		{name: "read failure without an ID", readFailure: true, wantStatus: http.StatusBadRequest},
		{name: "read failure with a valid ID", id: "client-id", readFailure: true, wantStatus: http.StatusBadRequest},
		{name: "read failure with an invalid ID", id: "invalid id", readFailure: true, wantStatus: http.StatusBadRequest},
		{name: "normal request with a valid ID", id: "client-id", wantNext: true, wantStatus: http.StatusNoContent},
		{name: "normal request with an invalid ID", id: "invalid id", wantStatus: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app := fiber.New(fiber.Config{ErrorHandler: managementErrorHandler(&API{Log: discardLogger{}})})
			app.Use(func(c fiber.Ctx) error {
				setRequestID(c, c.Get(RequestIDHeader))
				if tt.readFailure {
					c.Status(http.StatusBadRequest)
				}
				return c.Next()
			})
			app.Use(withRequestID)
			nextCalled := false
			app.Use(func(c fiber.Ctx) error {
				nextCalled = true
				return c.SendStatus(http.StatusNoContent)
			})

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			if tt.id != "" {
				req.Header.Set(RequestIDHeader, tt.id)
			}
			response := (&testAPI{app: app}).send(t, req)
			assert.Equal(t, tt.wantNext, nextCalled)
			assert.Equal(t, tt.wantStatus, response.Code)
			id := response.Header().Get(RequestIDHeader)
			if tt.id == "client-id" {
				assert.Equal(t, tt.id, id)
			} else {
				assert.Regexp(t, requestIDPattern, id)
			}
			if tt.readFailure {
				assert.Empty(t, response.Body.String(), "the listener writes the refusal after middleware traversal")
			} else if !tt.wantNext {
				requireTmfError(t, response, http.StatusBadRequest, CodeInvalidRequest)
			}
		})
	}
}

func TestManagementErrorHandler_classifiesAndRendersErrors(t *testing.T) {
	ctxmanager.Register([]ctxmanager.ContextProvider{xrequestid.XRequestIdProvider{}})

	const detail = "diagnostic that belongs in the logs"
	tests := []struct {
		name        string
		err         error
		readStatus  int
		wantStatus  int
		wantCode    errs.ErrorCode
		wantMessage string
		wantLog     bool
	}{
		{name: "wrapped API error", err: fmt.Errorf("wrapper: %w", notFound("domain missing")),
			wantStatus: http.StatusNotFound, wantCode: CodeNotFound, wantMessage: "domain missing"},
		{name: "wrapped middleware authentication error", err: fmt.Errorf("wrapper: %w", fiber.ErrUnauthorized),
			wantStatus: http.StatusUnauthorized, wantCode: CodeUnauthorized, wantMessage: "Unauthorized"},
		{name: "middleware access denied", err: fiber.ErrForbidden,
			wantStatus: http.StatusForbidden, wantCode: CodeForbidden, wantMessage: "Forbidden"},
		{name: "middleware not found", err: fiber.ErrNotFound,
			wantStatus: http.StatusNotFound, wantCode: CodeNotFound, wantMessage: "Not Found"},
		{name: "middleware bad request", err: fiber.NewError(http.StatusBadRequest, detail),
			wantStatus: http.StatusBadRequest, wantCode: CodeInvalidRequest, wantMessage: "Bad Request"},
		{name: "middleware rate limit", err: fiber.NewError(http.StatusTooManyRequests, detail),
			wantStatus: http.StatusTooManyRequests, wantCode: CodeInvalidRequest, wantMessage: "Too Many Requests"},
		{name: "read timeout", err: fiber.NewError(http.StatusRequestTimeout, detail), readStatus: http.StatusRequestTimeout,
			wantStatus: http.StatusRequestTimeout, wantCode: CodeInvalidRequest, wantMessage: "the request could not be read: Request Timeout"},
		{name: "read transport failure", err: fiber.ErrBadGateway, readStatus: http.StatusBadGateway,
			wantStatus: http.StatusBadGateway, wantCode: CodeInternal, wantMessage: "Bad Gateway"},
		{name: "plain service error", err: errors.New(detail), wantLog: true,
			wantStatus: http.StatusInternalServerError, wantCode: CodeInternal, wantMessage: internalErrorMessage},
		{name: "foreign catalog error", err: errs.NewError(errs.ErrorCode{Code: "OTHER-1", Title: "Other"}, detail, nil), wantLog: true,
			wantStatus: http.StatusInternalServerError, wantCode: CodeInternal, wantMessage: internalErrorMessage},
		{name: "Fiber internal error", err: fiber.ErrInternalServerError, wantLog: true,
			wantStatus: http.StatusInternalServerError, wantCode: CodeInternal, wantMessage: internalErrorMessage},
		{name: "wrapped Fiber server error", err: fmt.Errorf("wrapper: %w", fiber.NewError(http.StatusNotImplemented, detail)), wantLog: true,
			wantStatus: http.StatusNotImplemented, wantCode: CodeInternal, wantMessage: internalErrorMessage},
		{name: "Fiber status below 400", err: fiber.NewError(http.StatusFound, detail), wantLog: true,
			wantStatus: http.StatusInternalServerError, wantCode: CodeInternal, wantMessage: internalErrorMessage},
		{name: "Fiber status at 600", err: fiber.NewError(600, detail), wantLog: true,
			wantStatus: http.StatusInternalServerError, wantCode: CodeInternal, wantMessage: internalErrorMessage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			log := &recordingLogger{}
			app := fiber.New(fiber.Config{ErrorHandler: managementErrorHandler(&API{Log: log})})
			app.Use(func(c fiber.Ctx) error {
				if tt.readStatus != 0 {
					c.Status(tt.readStatus)
				}
				return tt.err
			})
			response := (&testAPI{app: app}).send(t, httptest.NewRequest(http.MethodGet, "/", nil))
			body := requireTmfError(t, response, tt.wantStatus, tt.wantCode)
			assert.Equal(t, tt.wantMessage, body.Message)
			assert.NotContains(t, response.Body.String(), detail)
			if tt.wantStatus == http.StatusUnauthorized {
				assert.Equal(t, "Bearer", response.Header().Get(fiber.HeaderWWWAuthenticate))
			}
			if tt.wantLog {
				line := log.find(t, "management API request failed")
				assert.Contains(t, line.message, tt.err.Error())
				id, err := xrequestid.Of(line.ctx)
				require.NoError(t, err)
				assert.Equal(t, body.Meta.RequestID, id.GetRequestId())
			} else {
				assert.Empty(t, log.lines)
			}
		})
	}
}

type panickingVerifier struct{}

func (panickingVerifier) Verify(context.Context, string) (*jwt.Token, error) {
	panic(fiber.NewError(http.StatusUnauthorized, "verifier panicked"))
}

func TestApp_answersRecoveredPanicsAsInternalErrors(t *testing.T) {
	h := newTestAPI(t)
	log := &recordingLogger{}
	h.api.Log = log
	verifier := Verifier(panickingVerifier{})
	h.api.verifier.Store(&verifier)

	response := h.call(t, http.MethodGet, BasePath+"/domains", listedCaller, nil)
	body := requireTmfError(t, response, http.StatusInternalServerError, CodeInternal)
	assert.Equal(t, internalErrorMessage, body.Message)
	assert.Empty(t, response.Header().Get(fiber.HeaderWWWAuthenticate))
	assert.NotContains(t, response.Body.String(), "verifier panicked")
	line := log.find(t, "management API request failed")
	assert.Contains(t, line.message, "verifier panicked")
	assert.Contains(t, line.message, `\n`)
	assert.Contains(t, line.message, "panickingVerifier.Verify")
	assert.NotContains(t, line.message, "\n")
	assert.NotContains(t, line.message, "\r")
	id, err := xrequestid.Of(line.ctx)
	require.NoError(t, err)
	assert.Equal(t, body.Meta.RequestID, id.GetRequestId())
}

func TestApp_refusesDuplicateRequestIDs(t *testing.T) {
	addr := listenForRawRequests(t, newTestAPI(t).app)
	for _, path := range []string{BasePath + "/domains", "/unmatched"} {
		t.Run(path, func(t *testing.T) {
			response := sendRawRequest(t, addr, "GET "+path+" HTTP/1.1\r\nHost: management\r\n"+
				"Authorization: Bearer "+testToken(listedCaller)+"\r\n"+
				RequestIDHeader+": first-id\r\n"+RequestIDHeader+": second-id\r\n\r\n")
			body := requireTmfError(t, response, http.StatusBadRequest, CodeInvalidRequest)
			assert.Equal(t, []string{RequestIDHeader}, body.Meta.Fields)
			assert.Regexp(t, requestIDPattern, body.Meta.RequestID)
			assert.NotContains(t, []string{"first-id", "second-id"}, body.Meta.RequestID)
		})
	}
}

// An oversized body gets a request ID whether Fiber replays the middleware
// for the method or goes directly to the error handler.
func TestApp_answersAnOversizedBodyWithARequestID(t *testing.T) {
	addr := listenForRawRequests(t, newTestAPI(t).app)
	path := BasePath + "/domains/" + testDomain + "/counter-resets"

	tests := []struct {
		name, method, path, wantID string
		sentIDs                    []string
	}{
		{name: "known method without an id", method: http.MethodPost, path: path},
		{name: "known method with an id", method: http.MethodPost, path: path, sentIDs: []string{"oversized-1"}, wantID: "oversized-1"},
		{name: "known method with an invalid id", method: http.MethodPost, path: path, sentIDs: []string{"invalid id"}},
		{name: "unknown method without an id", method: "FOO", path: path},
		{name: "unknown method with an id", method: "FOO", path: path, sentIDs: []string{"oversized-2"}, wantID: "oversized-2"},
		{name: "unknown method with an invalid id", method: "FOO", path: path, sentIDs: []string{"invalid id"}},
		{name: "known method with duplicate ids", method: http.MethodPost, path: path, sentIDs: []string{"first-id", "second-id"}},
		{name: "unknown method with duplicate ids", method: "FOO", path: path, sentIDs: []string{"first-id", "second-id"}},
		{name: "outside the API prefix", method: http.MethodPost, path: "/unmatched"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Fiber rejects the declared length before reading any body.
			var request strings.Builder
			fmt.Fprintf(&request, "%s %s HTTP/1.1\r\nHost: management\r\nContent-Length: %d\r\n", tt.method, tt.path, maxRequestBody+1)
			for _, id := range tt.sentIDs {
				fmt.Fprintf(&request, "%s: %s\r\n", RequestIDHeader, id)
			}
			request.WriteString("\r\n")
			response := sendRawRequest(t, addr, request.String())
			body := requireTmfError(t, response, http.StatusBadRequest, CodeInvalidRequest)
			if tt.wantID != "" {
				assert.Equal(t, tt.wantID, body.Meta.RequestID)
			} else {
				assert.Regexp(t, requestIDPattern, body.Meta.RequestID)
				assert.NotContains(t, tt.sentIDs, body.Meta.RequestID)
			}
			assert.Equal(t, "the request body is larger than the "+strconv.Itoa(maxRequestBody)+" bytes this API accepts", body.Message)
		})
	}
}

// The only acceptable end of a body is the end of the stream. Checking for a
// second well-formed JSON value catches {}{} alone: {}garbage ends in a syntax
// error and {}[] in a type error, and reading either as "nothing follows"
// accepts trailing data and runs the command. It matters most for the bulk
// reset, where the command is destructive. Whitespace is not data: a body
// written by a shell ends in a newline.
func TestDecodeJSON_refusesAnythingAfterTheValue(t *testing.T) {
	const valid = `{"selector":{"ruleIds":["orders"]},"dryRun":true}`
	cases := []struct{ name, body string }{
		{name: "trailing garbage", body: valid + "garbage"},
		{name: "a trailing array", body: valid + "[]"},
		{name: "a second object", body: valid + valid},
		{name: "a trailing NUL byte", body: valid + "\x00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestAPI(t)
			requireError(t, h.bulk(t, rawJSON(tc.body), "key-1", listedCaller),
				http.StatusBadRequest, CodeInvalidRequest)
		})
	}

	t.Run("a trailing newline is accepted", func(t *testing.T) {
		h := newTestAPI(t)
		response := h.bulk(t, rawJSON(valid+"\n"), "key-1", listedCaller)
		assert.Equal(t, http.StatusOK, response.Code, "body: %s", response.Body.String())
	})
}

// A compressed body is refused before it is inflated: the body limit counts
// the bytes on the wire, and 985 bytes of double gzip once grew past the
// memory limit of a replica and got it OOMKilled. The body here is a valid
// command, so only the encoding can refuse it.
func TestDecodeJSON_refusesACompressedBody(t *testing.T) {
	const valid = `{"selector":{"ruleIds":["orders"]},"dryRun":true}`
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write([]byte(valid))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	for _, encoding := range []string{"gzip", "br", "GZIP"} {
		t.Run(encoding, func(t *testing.T) {
			h := newTestAPI(t)
			target := BasePath + "/domains/" + testDomain + "/counter-resets"
			response := h.callWith(t, http.MethodPost, target, listedCaller, rawJSON(compressed.String()),
				func(request *http.Request) {
					request.Header.Set("Idempotency-Key", "key-1")
					request.Header.Set(fiber.HeaderContentEncoding, encoding)
				})
			requireError(t, response, http.StatusBadRequest, CodeInvalidRequest)
			assert.Contains(t, response.Body.String(), fiber.HeaderContentEncoding, "the refusal names the header")
		})
	}

	// A repeated encoding header must not cause the compressed body to be
	// inflated when the first header names identity.
	t.Run("identity, then gzip", func(t *testing.T) {
		h := newTestAPI(t)
		target := BasePath + "/domains/" + testDomain + "/counter-resets"
		response := h.callWith(t, http.MethodPost, target, listedCaller, rawJSON(compressed.String()),
			func(request *http.Request) {
				request.Header.Set("Idempotency-Key", "key-1")
				request.Header.Add(fiber.HeaderContentEncoding, "identity")
				request.Header.Add(fiber.HeaderContentEncoding, "gzip")
			})
		requireError(t, response, http.StatusBadRequest, CodeInvalidRequest)
	})

	t.Run("identity is accepted", func(t *testing.T) {
		h := newTestAPI(t)
		target := BasePath + "/domains/" + testDomain + "/counter-resets"
		response := h.callWith(t, http.MethodPost, target, listedCaller, rawJSON(valid),
			func(request *http.Request) {
				request.Header.Set("Idempotency-Key", "key-1")
				request.Header.Set(fiber.HeaderContentEncoding, "identity")
			})
		assert.Equal(t, http.StatusOK, response.Code, "body: %s", response.Body.String())
	})
}

// A media type is case-insensitive, so a client that spells it in capitals
// sends the same request as one that does not.
func TestDecodeJSON_readsTheContentTypeCaseInsensitively(t *testing.T) {
	const valid = `{"selector":{"ruleIds":["orders"]},"dryRun":true}`
	for _, contentType := range []string{"Application/JSON", "APPLICATION/JSON; charset=utf-8"} {
		t.Run(contentType, func(t *testing.T) {
			h := newTestAPI(t)
			target := BasePath + "/domains/" + testDomain + "/counter-resets"
			response := h.callWith(t, http.MethodPost, target, listedCaller, rawJSON(valid),
				func(request *http.Request) {
					request.Header.Set("Idempotency-Key", "key-1")
					request.Header.Set(fiber.HeaderContentType, contentType)
				})
			assert.Equal(t, http.StatusOK, response.Code, "body: %s", response.Body.String())
		})
	}
}
