package management

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// HEAD on a GET route keeps the status and sends no body bytes.
func TestApp_answersHeadOnAGetRoute(t *testing.T) {
	addr := listenForRawRequests(t, newTestAPI(t).app)
	conn := openRawRequest(t, addr, "HEAD "+BasePath+"/domains HTTP/1.1\r\nHost: management\r\n"+
		"Authorization: Bearer "+testToken(listedCaller)+"\r\nConnection: close\r\n\r\n")
	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{Method: http.MethodHead})
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()

	assert.Equal(t, http.StatusOK, response.StatusCode)
	// Read past the headers on the connection itself. net/http's HEAD
	// response body is empty even when the server sends bytes.
	raw, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Empty(t, raw, "bytes after the HEAD response headers")
}

func TestApp_answersRequestsRefusedWhileReadingInTheTmfEnvelope(t *testing.T) {
	h := newTestAPI(t)
	addr := listenForRawRequests(t, h.app)
	path := BasePath + "/domains/" + testDomain + "/counter-resets"
	token := testToken(listedCaller)
	authorization := "Authorization: Bearer " + token + "\r\n"
	readBuffer := h.app.Config().ReadBufferSize

	tests := []struct {
		name, request, wantMessage string
		wantStatus                 int
	}{
		{
			// Fill the buffer without ending the headers so the connection
			// has no unread input when fasthttp sends the response.
			name:        "headers over the read buffer",
			request:     paddedHeaders("GET "+BasePath+"/domains HTTP/1.1\r\nHost: management\r\n", readBuffer),
			wantMessage: fmt.Sprintf("the request line and headers are larger than the %d bytes this API accepts", readBuffer),
			wantStatus:  http.StatusRequestHeaderFieldsTooLarge,
		},
		{
			name:        "malformed Content-Length",
			request:     "POST " + path + " HTTP/1.1\r\nHost: management\r\n" + authorization + "Content-Length: abc\r\n\r\n",
			wantMessage: "the request could not be parsed as HTTP/1.1",
			wantStatus:  http.StatusBadRequest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := sendRawRequest(t, addr, tt.request)
			body := requireReadRefusal(t, response, tt.wantStatus)
			assert.Equal(t, tt.wantMessage, body.Message)
			assert.NotContains(t, response.Body.String(), "Authorization", "response headers must not quote the request")
			assert.NotContains(t, response.Body.String(), token, "response body must not quote the bearer token")
		})
	}
}

func TestApp_answersFiberRefusalsBeforeRoutingInPlainText(t *testing.T) {
	addr := listenForRawRequests(t, newTestAPI(t).app)
	tests := []struct {
		name, request string
		wantStatus    int
	}{
		{
			name:       "unrecognized method",
			request:    "FOO " + BasePath + "/domains HTTP/1.1\r\nHost: management\r\n\r\n",
			wantStatus: http.StatusNotImplemented,
		},
		{
			name: "too many trailer names",
			request: "POST " + BasePath + "/simulations HTTP/1.1\r\nHost: management\r\n" +
				"Transfer-Encoding: chunked\r\n" +
				"Trailer: a, b, c, d, e, f, g, h, i, j, k, l, m, n, o, p, q\r\n\r\n" +
				"2\r\n{}\r\n0\r\n\r\n",
			wantStatus: http.StatusRequestHeaderFieldsTooLarge,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			response := sendRawRequest(t, addr, tt.request)
			require.Equal(t, tt.wantStatus, response.Code, "body: %s", response.Body)
			assert.Empty(t, response.Header().Get(RequestIDHeader))
			assert.True(t, strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain"))
			assert.Equal(t, http.StatusText(tt.wantStatus), response.Body.String())
		})
	}
}

func requireReadRefusal(t *testing.T, response *testResponse, status int) errorBody {
	t.Helper()
	assert.Equal(t, "application/json", response.Header().Get("Content-Type"))
	body := requireError(t, response, status, CodeInvalidRequest)
	assert.Equal(t, "NC.TMFErrorResponse.v1.0", body.Type)
	assert.Equal(t, strconv.Itoa(status), body.Status)
	return body
}

func listenForRawRequests(t *testing.T, app *fiber.App) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = app.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true})
	}()
	t.Cleanup(func() {
		_ = app.Shutdown()
		_ = listener.Close()
		<-done
	})
	return listener.Addr().String()
}

// paddedHeaders pads head with one header to exactly size bytes, without the
// blank line that ends the headers.
func paddedHeaders(head string, size int) string {
	const name = "X-Padding: "
	return head + name + strings.Repeat("a", size-len(head)-len(name))
}

func openRawRequest(t *testing.T, addr, request string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.NoError(t, conn.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = io.WriteString(conn, request)
	require.NoError(t, err)
	return conn
}

func sendRawRequest(t *testing.T, addr, request string) *testResponse {
	t.Helper()
	conn := openRawRequest(t, addr, request)
	defer func() { _ = conn.Close() }()
	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer func() { require.NoError(t, response.Body.Close()) }()
	raw, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return &testResponse{Code: response.StatusCode, Body: bytes.NewBuffer(raw), header: response.Header}
}
