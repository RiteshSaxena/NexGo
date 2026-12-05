package nexgo

import (
	"net/http"
)

// HandlerFunc is the raw handler shape. Most routes use Handle / Respond
// instead, which bind and validate a typed DTO for you.
type HandlerFunc func(c *Ctx) error

// Middleware wraps a handler. It runs before guards.
// Middleware chains are composed once at startup, so each layer costs one
// function call per request.
type Middleware func(next HandlerFunc) HandlerFunc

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
func FromHTTP(mw func(http.Handler) http.Handler) Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			orig := c.rw.ResponseWriter
			var err error
			called := false
			h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				c.Request = r
				c.rw.ResponseWriter = w
				err = next(c)
			}))
			h.ServeHTTP(&tracker{ResponseWriter: orig, rw: &c.rw}, c.Request)
			c.rw.ResponseWriter = orig
			if !called && !c.rw.wroteHeader {
				return nil
			}
			return err
		}
	}
}

// tracker marks the Ctx's writer as written when net/http middleware writes
// to the response directly (e.g. rejects a request without calling next).
type tracker struct {
	http.ResponseWriter
	rw *responseWriter
}

func (t *tracker) WriteHeader(code int) {
	if !t.rw.wroteHeader {
		t.rw.status, t.rw.wroteHeader = code, true
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *tracker) Write(b []byte) (int, error) {
	if !t.rw.wroteHeader {
		t.rw.status, t.rw.wroteHeader = http.StatusOK, true
	}
	return t.ResponseWriter.Write(b)
}

func (t *tracker) Unwrap() http.ResponseWriter { return t.ResponseWriter }
