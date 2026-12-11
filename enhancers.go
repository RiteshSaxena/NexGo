package xenon

import (
	"bufio"
	"io"
	"net"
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
//	func (m *RateLimit) Wrap(next xenon.HandlerFunc) xenon.HandlerFunc {
//		return func(c *xenon.Ctx) error { ...; return next(c) }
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

// CanActivate calls f.
func (f GuardFunc) CanActivate(c *Ctx) (bool, error) { return f(c) }

// CallHandler invokes the rest of the pipeline and returns the handler's
// result before it is serialized.
type CallHandler func(c *Ctx) (any, error)

// Interceptor wraps handler execution. It can run
// code before/after, transform the result, map errors, or short-circuit.
//
//	func (Timing) Intercept(c *xenon.Ctx, next xenon.CallHandler) (any, error) {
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

// Intercept calls f.
func (f InterceptorFunc) Intercept(c *Ctx, next CallHandler) (any, error) { return f(c, next) }

// Pipe transforms or validates a typed handler's input after binding and
// built-in validation. value is a pointer to the DTO, so pipes mutate in place.
type Pipe interface {
	Transform(c *Ctx, value any) error
}

// PipeFunc adapts a function to Pipe.
type PipeFunc func(c *Ctx, value any) error

// Transform calls f.
func (f PipeFunc) Transform(c *Ctx, value any) error { return f(c, value) }

// ExceptionFilter handles errors. Return nil once you have
// written a response; return an error (the same or a new one) to pass it to the
// next filter, ending at the default filter.
type ExceptionFilter interface {
	Catch(c *Ctx, err error) error
}

// FilterFunc adapts a function to ExceptionFilter.
type FilterFunc func(c *Ctx, err error) error

// Catch calls f.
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
// Errors from the rest of the pipeline are turned into responses inside the
// wrapped handler, so the middleware sees (and may buffer) the real error
// response. Middleware registered outside this one sees the matched route,
// params, status and size afterwards, but not the error value itself.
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
				app.runWrapped(ic, next)
				inner = ic // published to the caller by the CompareAndSwap below
				// If this fails the caller abandoned us: ic stays with this
				// goroutine and is garbage-collected instead of pooled.
				state.CompareAndSwap(running, finished)
			}))
			h.ServeHTTP(tr, c.Request)

			// What the middleware wrote to the real response.
			if tr.wrote && !c.rw.wroteHeader {
				c.rw.status, c.rw.wroteHeader = tr.status, true
			}
			c.rw.size += tr.size
			if state.CompareAndSwap(notCalled, abandoned) || state.CompareAndSwap(running, abandoned) {
				// Either the middleware answered without calling next, or the
				// handler goroutine outlived it.
				return nil
			}
			// Let outer middleware see what happened inside.
			c.params, c.route = inner.params, inner.route
			c.locals = append(c.locals[:0], inner.locals...)
			if inner.rw.wroteHeader && !c.rw.wroteHeader {
				c.rw.status, c.rw.wroteHeader = inner.rw.status, true
			}
			c.app.release(inner)
			return nil
		}
	}
}

// runWrapped runs the rest of the pipeline inside a FromHTTP layer and turns
// any error or panic into a response there, using the route's filters once a
// route has matched and the global filters before that.
func (a *App) runWrapped(c *Ctx, next HandlerFunc) {
	defer func() {
		if rec := recover(); rec != nil {
			a.handleError(c, a.filtersFor(c), a.recovered(c, rec))
		}
	}()
	if err := next(c); err != nil {
		a.handleError(c, a.filtersFor(c), err)
	}
}

func (a *App) filtersFor(c *Ctx) []ExceptionFilter {
	if c.route != nil {
		return c.route.filters // already ends with the global filters
	}
	return a.filters
}

// tracker records what net/http middleware wrote to the real response (e.g.
// rejected a request without calling next), and passes streaming and
// connection upgrades through.
type tracker struct {
	http.ResponseWriter
	wrote  bool
	status int
	size   int64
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
	n, err := t.ResponseWriter.Write(b)
	t.size += int64(n)
	return n, err
}

// Flush forwards to the underlying writer, so streaming (SSE) works behind
// net/http middleware.
func (t *tracker) Flush() {
	if !t.wrote {
		t.status, t.wrote = http.StatusOK, true
	}
	_ = http.NewResponseController(t.ResponseWriter).Flush()
}

// Hijack forwards to the underlying writer, so connection upgrades
// (WebSockets) work behind net/http middleware.
func (t *tracker) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(t.ResponseWriter).Hijack()
	if err == nil && !t.wrote {
		t.status, t.wrote = http.StatusSwitchingProtocols, true // as Ctx reports for a hijack
	}
	return conn, rw, err
}

// ReadFrom keeps io.Copy's sendfile fast path.
func (t *tracker) ReadFrom(r io.Reader) (int64, error) {
	if !t.wrote {
		t.status, t.wrote = http.StatusOK, true
	}
	var n int64
	var err error
	if rf, ok := t.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(r)
	} else {
		n, err = io.Copy(writerOnly{t.ResponseWriter}, r)
	}
	t.size += n
	return n, err
}

func (t *tracker) Unwrap() http.ResponseWriter { return t.ResponseWriter }
