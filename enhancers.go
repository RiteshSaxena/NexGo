package nexgo

import (
	"net/http"
	"slices"
	"sync/atomic"
)

// HandlerFunc is the raw handler shape. Most routes use Handle / Respond
// instead, which bind and validate a typed DTO for you.
type HandlerFunc func(c *Ctx) error

// Middleware wraps a handler. It runs before guards.
// Middleware chains are composed once at startup, so each layer costs one
// function call per request.
type Middleware func(next HandlerFunc) HandlerFunc

// MiddlewareHandler is middleware as a type. Pass its constructor to Use,
// Router.Use or Middlewares and the constructor's parameters are injected,
// just like a guard's:
//
//	type RateLimit struct{ store *redis.Client }
//
//	func NewRateLimit(store *redis.Client) *RateLimit { return &RateLimit{store} }
//
//	func (m *RateLimit) Wrap(next nexgo.HandlerFunc) nexgo.HandlerFunc {
//		return func(c *nexgo.Ctx) error { ...; return next(c) }
//	}
//
//	app.Use(NewRateLimit)
type MiddlewareHandler interface {
	Wrap(next HandlerFunc) HandlerFunc
}

// Guard decides whether a request may proceed.
// Returning false yields 403 Forbidden; return an *HTTPError for anything else
// (e.g. Unauthorized).
type Guard interface {
	CanActivate(c *Ctx) (bool, error)
}

// GuardFunc adapts a function to Guard.
type GuardFunc func(c *Ctx) (bool, error)

func (f GuardFunc) CanActivate(c *Ctx) (bool, error) { return f(c) }

// CallHandler invokes the rest of the pipeline and returns the handler's
// result before it is serialized.
type CallHandler func(c *Ctx) (any, error)

// Interceptor wraps handler execution. It can run
// code before/after, transform the result, map errors, or short-circuit.
//
//	func (Timing) Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
//		start := time.Now()
//		res, err := next(c)
//		c.SetHeader("X-Response-Time", time.Since(start).String())
//		return res, err
//	}
type Interceptor interface {
	Intercept(c *Ctx, next CallHandler) (any, error)
}

// InterceptorFunc adapts a function to Interceptor.
type InterceptorFunc func(c *Ctx, next CallHandler) (any, error)

func (f InterceptorFunc) Intercept(c *Ctx, next CallHandler) (any, error) { return f(c, next) }

// Pipe transforms or validates a typed handler's input after binding and
// built-in validation. value is a pointer to the DTO, so pipes mutate in place.
type Pipe interface {
	Transform(c *Ctx, value any) error
}

// PipeFunc adapts a function to Pipe.
type PipeFunc func(c *Ctx, value any) error

func (f PipeFunc) Transform(c *Ctx, value any) error { return f(c, value) }

// ExceptionFilter handles errors. Return nil once you have
// written a response; return an error (the same or a new one) to pass it to the
// next filter, ending at the default filter.
type ExceptionFilter interface {
	Catch(c *Ctx, err error) error
}

// FilterFunc adapts a function to ExceptionFilter.
type FilterFunc func(c *Ctx, err error) error

func (f FilterFunc) Catch(c *Ctx, err error) error { return f(c, err) }

// Validatable lets a DTO validate itself after binding; it runs after the
// `validate:"..."` struct tags. Return an *HTTPError to control the response.
type Validatable interface {
	Validate() error
}

// Responder lets a handler result write its own response (files, streams,
// custom content types).
type Responder interface {
	Respond(c *Ctx, status int) error
}

// FromHTTP adapts standard net/http middleware (func(http.Handler) http.Handler)
// so the whole Go ecosystem works. Native Middleware is faster: this adapter
// allocates per request.
//
// The wrapped handler runs with its own Ctx. Middleware that keeps the handler
// running after it has responded, such as http.TimeoutHandler, therefore never
// shares a Ctx with the next request: an abandoned Ctx is simply not pooled.
func FromHTTP(mw func(http.Handler) http.Handler) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			const (
				notCalled = iota
				running
				finished
				abandoned
			)
			var (
				state atomic.Int32
				inner *Ctx
				err   error
			)
			// The handler may start after this middleware has returned and c
			// has been reused, so it must only touch this snapshot, never c.
			app, ps, rt, locals := c.app, c.params, c.route, slices.Clone(c.locals)
			tr := &tracker{ResponseWriter: c.rw.ResponseWriter}
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !state.CompareAndSwap(notCalled, running) {
					return // too late: the caller already gave up on us
				}
				ic := app.pool.Get().(*Ctx)
				ic.reset(w, r)
				ic.params, ic.route = ps, rt
				ic.locals = append(ic.locals, locals...)
				e := next(ic)
				inner, err = ic, e // published to the caller by the CompareAndSwap below
				// If this fails the caller abandoned us: ic stays with this
				// goroutine and is garbage-collected instead of pooled.
				state.CompareAndSwap(running, finished)
			}))
			h.ServeHTTP(tr, c.Request)

			// What the middleware wrote to the real response.
			if tr.wrote && !c.rw.wroteHeader {
				c.rw.status, c.rw.wroteHeader = tr.status, true
			}
			if state.CompareAndSwap(notCalled, abandoned) || state.CompareAndSwap(running, abandoned) {
				// Either the middleware answered without calling next, or the
				// handler goroutine outlived it.
				return nil
			}
			c.locals = append(c.locals[:0], inner.locals...)
			c.app.release(inner)
			return err
		}
	}
}

// tracker records whether net/http middleware wrote to the real response
// (e.g. rejected a request without calling next).
type tracker struct {
	http.ResponseWriter
	wrote  bool
	status int
}

func (t *tracker) WriteHeader(code int) {
	if !t.wrote {
		t.status, t.wrote = code, true
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *tracker) Write(b []byte) (int, error) {
	if !t.wrote {
		t.status, t.wrote = http.StatusOK, true
	}
	return t.ResponseWriter.Write(b)
}

func (t *tracker) Unwrap() http.ResponseWriter { return t.ResponseWriter }
