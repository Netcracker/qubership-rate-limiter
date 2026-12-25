package management

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	engine "github.com/netcracker/qubership-rate-limiter/engine"
	"github.com/netcracker/qubership-rate-limiter/engine/model"
	counters "github.com/netcracker/qubership-rate-limiter/engine/store"
	"github.com/netcracker/qubership-rate-limiter/service/internal/records"
	"github.com/netcracker/qubership-rate-limiter/service/internal/store"
)

type storeDeadline chan error

func (d storeDeadline) wait(ctx context.Context) error {
	err := waitForStoreDeadline(ctx)
	select {
	case d <- err:
	default:
	}
	return err
}

func waitForStoreDeadline(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("the store context has no deadline")
	}
	// Bound the fake store's wait even if the request context never ends.
	watchdog := time.NewTimer(5 * time.Second)
	defer watchdog.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-watchdog.C:
		return errors.New("the store context did not end within 5 seconds")
	}
}

type silentCounters struct {
	counters.Store
	deadline storeDeadline
}

func (s silentCounters) Scan(ctx context.Context, _, _ string, _ int) ([]string, string, error) {
	return nil, "", s.deadline.wait(ctx)
}

func (s silentCounters) Peek(ctx context.Context, _ []counters.Bucket) ([]counters.Verdict, error) {
	return nil, s.deadline.wait(ctx)
}

type silentAddressedReset struct {
	records.Store
	deadline storeDeadline
}

func (s silentAddressedReset) Reset(ctx context.Context, _ records.Addressed) (records.AddressedOutcome, error) {
	return records.AddressedOutcome{}, s.deadline.wait(ctx)
}

type silentResetLookup struct {
	records.Store
	deadline storeDeadline
}

func (s silentResetLookup) Lookup(ctx context.Context, _ records.Keys) (records.Record, error) {
	return records.Record{}, s.deadline.wait(ctx)
}

type silentBulkAcceptance struct {
	records.Store
	deadline storeDeadline
}

func (s silentBulkAcceptance) Accept(ctx context.Context, _ records.Acceptance) (records.Accepted, error) {
	return records.Accepted{}, s.deadline.wait(ctx)
}

type silentBulkFinalization struct {
	records.Store
	deadline storeDeadline
}

func (s silentBulkFinalization) Finalize(ctx context.Context, _ records.Finalize) (records.Record, error) {
	return records.Record{}, s.deadline.wait(ctx)
}

func TestFailClosed_storeCallsEndAtTheRequestDeadline(t *testing.T) {
	previous := requestTimeout
	requestTimeout = 50 * time.Millisecond
	t.Cleanup(func() { requestTimeout = previous })

	const requestID = "trace-deadline"
	domainPath := BasePath + "/domains/" + testDomain
	bulkPreview := map[string]any{
		"selector": map[string]any{"ruleIds": []string{"orders"}},
		"dryRun":   true,
	}
	for _, tc := range []struct {
		name      string
		method    string
		target    string
		body      any
		prepare   func(*testing.T, *testAPI, storeDeadline)
		logPrefix string
	}{
		{
			name:   "list counters",
			method: http.MethodGet,
			target: domainPath + "/counters",
			prepare: func(_ *testing.T, h *testAPI, deadline storeDeadline) {
				h.api.Counters = silentCounters{Store: h.counters, deadline: deadline}
			},
		},
		{
			name:   "addressed reset",
			method: http.MethodDelete,
			target: domainPath + "/counters?" + addressAlice,
			prepare: func(_ *testing.T, h *testAPI, deadline storeDeadline) {
				h.api.Records = silentAddressedReset{Store: h.records, deadline: deadline}
			},
		},
		{
			name:   "simulation",
			method: http.MethodPost,
			target: BasePath + "/simulations",
			body: SimulationRequest{
				Domain: testDomain,
				Path:   "/api/orders",
				Method: http.MethodGet,
				Keys:   map[string][]string{model.KeySub: {"alice"}},
			},
			prepare: func(_ *testing.T, h *testAPI, deadline storeDeadline) {
				h.api.Rules.Replace(store.NewRuleSet(map[string]store.Domain{
					testDomain: {
						Engine:   engine.New(h.snapshot, silentCounters{Store: h.counters, deadline: deadline}),
						Snapshot: h.snapshot,
						Version:  h.version,
					},
				}))
			},
		},
		{
			name:   "look up an addressed reset on retry",
			method: http.MethodDelete,
			target: domainPath + "/counters?" + addressAlice,
			prepare: func(t *testing.T, h *testAPI, deadline storeDeadline) {
				response := h.reset(t, addressAlice, "key-1", listedCaller)
				require.Equal(t, http.StatusOK, response.Code, "body: %s", response.Body.String())
				h.api.Records = silentResetLookup{Store: h.records, deadline: deadline}
			},
			logPrefix: "failed to read a reset record",
		},
		{
			name:   "accept a bulk reset",
			method: http.MethodPost,
			target: domainPath + "/counter-resets",
			body:   bulkPreview,
			prepare: func(_ *testing.T, h *testAPI, deadline storeDeadline) {
				h.api.Records = silentBulkAcceptance{Store: h.records, deadline: deadline}
			},
		},
		{
			name:   "finalize an interrupted bulk reset",
			method: http.MethodPost,
			target: domainPath + "/counter-resets",
			body:   bulkPreview,
			prepare: func(t *testing.T, h *testAPI, deadline storeDeadline) {
				h.plantDeadSweep(t, records.Progress{})
				h.api.Records = silentBulkFinalization{Store: h.records, deadline: deadline}
			},
			logPrefix: "failed to finalize an interrupted bulk reset",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestAPI(t)
			deadline := make(storeDeadline, 1)
			tc.prepare(t, h, deadline)
			log := &recordingLogger{}
			h.api.Log = log

			response := h.callWith(t, tc.method, tc.target, listedCaller, tc.body, func(request *http.Request) {
				request.Header.Set(headerIdempotencyKey, "key-1")
				request.Header.Set(RequestIDHeader, requestID)
			})

			requireError(t, response, http.StatusServiceUnavailable, CodeStoreDown)
			select {
			case err := <-deadline:
				assert.ErrorIs(t, err, context.DeadlineExceeded)
			default:
				t.Fatal("the request did not reach the unresponsive store call")
			}
			if tc.logPrefix != "" {
				assert.Equal(t, requestID, loggedRequestID(log.find(t, tc.logPrefix)))
			}
		})
	}
}
