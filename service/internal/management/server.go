package management

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/gofiber/fiber/v3"

	fiberserver "github.com/netcracker/qubership-core-lib-go-fiber-server-utils/v3"
	"github.com/netcracker/qubership-core-lib-go-fiber-server-utils/v3/security"
	"github.com/netcracker/qubership-core-lib-go/v3/serviceloader"
	"github.com/netcracker/qubership-core-lib-go/v3/utils"
)

// Timeouts for the management listener. They are deliberately generous
// compared with the decision path: these calls talk to the counter store, and a
// reset of a busy rule looks its keys up before it drops them.
const (
	// DefaultReadTimeout bounds how long a connection may take to send its
	// request, which is what stops a slow-loris from holding one open.
	DefaultReadTimeout = 10 * time.Second

	// DefaultWriteTimeout bounds an ordinary response.
	DefaultWriteTimeout = 60 * time.Second

	// DefaultIdleTimeout closes a kept-alive connection nobody is using.
	DefaultIdleTimeout = 120 * time.Second

	// DefaultDrainTimeout bounds how long shutdown waits for in-flight calls.
	DefaultDrainTimeout = 10 * time.Second
)

// NewApp builds the platform's Fiber app with this API mounted on it.
//
// The app comes from the platform builder rather than from net/http, so this
// service answers like every other service of the platform: the same context
// propagation, the same security middleware, and the same TMF error envelope
// for anything the handlers do not answer themselves. The instrumentation
// endpoints stay off, because health and metrics are served on the probe and
// metrics listeners and a second copy of them here would be a second answer
// to the same question.
func NewApp(api *API) (*fiber.App, error) {
	// The builder requires a security middleware to be registered. A deployment
	// that installs its own registers it first and wins by priority; without
	// one the platform's pass-through applies, and authorization stays this
	// package's own path-and-verb check.
	if _, found := serviceloader.Load[security.SecurityMiddleware](); !found {
		serviceloader.Register(1, &security.DummyFiberServerSecurityMiddleware{})
	}

	app, err := fiberserver.New(fiber.Config{
		AppName:      "ratelimit-management",
		ReadTimeout:  DefaultReadTimeout,
		WriteTimeout: DefaultWriteTimeout,
		IdleTimeout:  DefaultIdleTimeout,
		// Bound the body before decodeJSON receives it.
		BodyLimit:    maxRequestBody,
		ErrorHandler: managementErrorHandler(api),
	}).Process()
	if err != nil {
		return nil, fmt.Errorf("build the management app: %w", err)
	}

	api.Register(app)

	// Answer unmatched paths that reach the router in the TMF envelope.
	// Register this after every route so it serves as the fallback.
	app.Use(withRequestID, func(c fiber.Ctx) error {
		return notFound("no endpoint serves " + c.Method() + " on this path")
	})
	return app, nil
}

// Runner serves the management app on its own listener until its context ends.
type Runner struct {
	Addr string
	App  *fiber.App

	// API is the mounted API. Start ties its accepted sweeps to this runner's
	// context: a client that goes away does not stop them, and shutdown does.
	API *API

	Log Logger

	// DrainTimeout is how long in-flight calls may hold up shutdown; zero or
	// less is DefaultDrainTimeout.
	DrainTimeout time.Duration

	// bound is the address the listener actually took. The port is the kernel's
	// choice when the address ends in :0, so it can only be read back.
	bound atomic.Pointer[string]
}

// boundAddr is the address this runner listens on, empty before it does.
func (r *Runner) boundAddr() string {
	if addr := r.bound.Load(); addr != nil {
		return *addr
	}
	return ""
}

// Start listens and serves until ctx is cancelled.
func (r *Runner) Start(ctx context.Context) error {
	listener, err := r.listen()
	if err != nil {
		return err
	}

	if r.API != nil {
		r.API.StartBackground(ctx)
	}

	addr := listener.Addr().String()
	r.bound.Store(&addr)

	served := make(chan error, 1)
	go func() { served <- r.App.Listener(listener, fiber.ListenConfig{DisableStartupMessage: true}) }()

	r.Log.InfoC(ctx, "management API listening address=%v basePath=%v", addr, BasePath)

	select {
	case err := <-served:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("serve the management API: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	drainTimeout := r.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = DefaultDrainTimeout
	}
	if err := r.App.ShutdownWithTimeout(drainTimeout); err != nil {
		r.Log.InfoC(ctx, "management API drain timed out, closing connections timeout=%v", drainTimeout)
	}
	// Shutdown closes only the listeners the server has registered, and the
	// server registers this one when Serve starts, which can be after Shutdown
	// has returned. Closing it here ends Serve in either order.
	_ = listener.Close()
	<-served
	r.Log.InfoC(ctx, "management API stopped")
	return nil
}

const internalErrorMessage = "an internal error prevented the request from completing. Check the service logs for this X-Request-Id."

// managementErrorHandler adopts a request ID when middleware did not check it
// and renders every error in the TMF envelope. Read failures use fixed
// messages, and an oversized body maps from 413 to 400. Middleware and handler
// errors retain their client status and authentication challenge. Unexpected
// service errors are logged with the request ID and return a generic message.
func managementErrorHandler(api *API) fiber.ErrorHandler {
	return func(c fiber.Ctx, err error) error {
		statusAtRequestIDCheck, idChecked := c.Locals(requestIDStatusKey{}).(int)
		if !idChecked {
			adoptRequestID(c)
		}

		var failure *apiError
		if errors.As(err, &failure) {
			return failure.Handle(c)
		}

		status := http.StatusInternalServerError
		var fiberFailure *fiber.Error
		if errors.As(err, &fiberFailure) {
			if fiberFailure.Code >= 400 && fiberFailure.Code < 600 {
				status = fiberFailure.Code
				// Fiber seeds the status before invoking middleware on a read
				// failure. The request ID check records it before routing.
				if status == c.Response().StatusCode() && (!idChecked || statusAtRequestIDCheck == status) {
					return requestReadError(c, status).Handle(c)
				}
			}
			if status < http.StatusInternalServerError {
				code := CodeInvalidRequest
				switch status {
				case http.StatusUnauthorized:
					code = CodeUnauthorized
				case http.StatusForbidden:
					code = CodeForbidden
				case http.StatusNotFound:
					code = CodeNotFound
				}
				response := errorf(code, http.StatusText(status))
				response.statusOverride = status
				return response.Handle(c)
			}
		}

		api.Log.ErrorC(c.Context(), "management API request failed error=%q", fmt.Sprintf("%+v", err))
		response := errorf(CodeInternal, internalErrorMessage)
		response.statusOverride = status
		return response.Handle(c)
	}
}

func requestReadError(c fiber.Ctx, status int) *apiError {
	var response *apiError
	switch status {
	case http.StatusRequestEntityTooLarge:
		response = invalid(fmt.Sprintf("the request body is larger than the %d bytes this API accepts", maxRequestBody))
		status = http.StatusBadRequest
	case http.StatusRequestHeaderFieldsTooLarge:
		response = invalid(fmt.Sprintf("the request line and headers are larger than the %d bytes this API accepts", c.App().Config().ReadBufferSize))
	case http.StatusBadRequest:
		response = invalid("the request could not be parsed as HTTP/1.1")
	default:
		if status < http.StatusInternalServerError {
			response = invalid("the request could not be read: " + http.StatusText(status))
		} else {
			response = errorf(CodeInternal, http.StatusText(status))
		}
	}
	response.statusOverride = status
	return response
}

// listen opens the socket, honoring the platform's TLS configuration: a
// deployment that turns TLS on turns it on for every listener at once, and the
// one left in plaintext would be the one that matters. These endpoints lift
// limits.
func (r *Runner) listen() (net.Listener, error) {
	// One socket, opened the same way either way, and wrapped when TLS is on.
	// Taking the network from the fiber config instead would make TLS decide
	// the address family: its default is tcp4, so turning platform TLS on would
	// silently take this listener off an IPv6-only pod while RLS and metrics
	// kept answering.
	listener, err := net.Listen("tcp", r.Addr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", r.Addr, err)
	}
	if utils.IsTlsEnabled() {
		return tls.NewListener(listener, utils.GetTlsConfig()), nil
	}
	return listener, nil
}
