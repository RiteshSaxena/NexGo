package nexgo

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// JSONCodec encodes responses and decodes request bodies. The default uses
// the standard library's encoding/json/v2; swap in sonic, go-json, etc. with
// WithJSONCodec.
type JSONCodec interface {
	Encode(w io.Writer, v any) error
	Decode(r io.Reader, v any) error
}

type stdJSON struct{}

func (stdJSON) Encode(w io.Writer, v any) error { return json.MarshalWrite(w, v) }
func (stdJSON) Decode(r io.Reader, v any) error { return json.UnmarshalRead(r, v) }

// App is a NexGo application. It implements
// http.Handler, so it plugs into any Go server, test or serverless adapter.
type App struct {
	root    *moduleInst
	c       *container
	router  router
	logger  *slog.Logger
	codec   JSONCodec
	maxBody int64

	validate        bool
	globalPrefix    string
	globalMW        []Middleware
	globalGuards    []any
	globalIcpts     []any
	globalFilters   []any
	globalPipes     []any
	shutdownTimeout time.Duration
	serverOpts      []func(*http.Server)
	quietRoutes     bool

	enhancerCache map[enhancerKey]any
	filters       []ExceptionFilter // resolved global filters
	handler       HandlerFunc
	pool          sync.Pool

	initOnce sync.Once
	initErr  error
	ready    atomic.Bool

	mu         sync.Mutex
	server     *http.Server
	shutdownMu sync.Once
	routes     []RouteInfo
}

// RouteInfo describes a registered route.
type RouteInfo struct {
	Method     string
	Path       string
	Controller string
}

// Option configures an App.
type Option func(*App)

// WithLogger sets the structured logger. It is also injectable as *slog.Logger.
func WithLogger(l *slog.Logger) Option { return func(a *App) { a.logger = l } }

// WithJSONCodec replaces the JSON encoder/decoder.
func WithJSONCodec(c JSONCodec) Option { return func(a *App) { a.codec = c } }

// WithMaxBodySize limits JSON request bodies (default 4 MiB; <= 0 disables).
func WithMaxBodySize(n int64) Option { return func(a *App) { a.maxBody = n } }

// WithoutValidation turns off `validate` struct-tag checks.
func WithoutValidation() Option { return func(a *App) { a.validate = false } }

// WithShutdownTimeout bounds graceful shutdown (default 10s).
func WithShutdownTimeout(d time.Duration) Option { return func(a *App) { a.shutdownTimeout = d } }

// WithServer customizes the *http.Server used by Listen (timeouts, TLS, ...).
func WithServer(fn func(*http.Server)) Option {
	return func(a *App) { a.serverOpts = append(a.serverOpts, fn) }
}

// WithQuietRoutes skips the "Mapped route" startup logs.
func WithQuietRoutes() Option { return func(a *App) { a.quietRoutes = true } }

// Override replaces provider T with value before anything is constructed,
// which is how tests swap in fakes:
//
//	app, _ := nexgo.Create(AppModule, nexgo.Override[UserRepository](fakeRepo{}))
func Override[T any](value T) Option {
	return func(a *App) {
		v := reflect.New(reflect.TypeFor[T]()).Elem()
		v.Set(reflect.ValueOf(&value).Elem())
		a.c.overrides[reflect.TypeFor[T]()] = v
	}
}

// Create builds the dependency graph from the root module, instantiates every
// provider and controller, and runs OnModuleInit hooks.
func Create(root *ModuleDef, opts ...Option) (*App, error) {
	a := &App{
		c:               newContainer(),
		logger:          slog.Default(),
		codec:           stdJSON{},
		maxBody:         4 << 20,
		validate:        true,
		shutdownTimeout: 10 * time.Second,
		enhancerCache:   map[enhancerKey]any{},
	}
	for _, o := range opts {
		o(a)
	}
	a.pool.New = func() any { return &Ctx{app: a} }
	a.c.builtins[reflect.TypeFor[*slog.Logger]()] = reflect.ValueOf(a.logger)

	rootInst, err := a.c.build(root)
	if err != nil {
		return nil, err
	}
	a.root = rootInst
	ctx := context.Background()
	for _, inst := range a.c.instances {
		if h, ok := inst.(OnModuleInit); ok {
			if err := h.OnModuleInit(ctx); err != nil {
				return nil, fmt.Errorf("nexgo: OnModuleInit of %T: %w", inst, err)
			}
		}
	}
	return a, nil
}

// Get returns the provider registered for T.
func Get[T any](a *App) (T, error) {
	var zero T
	v, ok := a.c.find(reflect.TypeFor[T]())
	if !ok {
		return zero, fmt.Errorf("nexgo: no provider for %s", reflect.TypeFor[T]())
	}
	return v.Interface().(T), nil
}

// MustGet is Get that panics.
func MustGet[T any](a *App) T {
	v, err := Get[T](a)
	if err != nil {
		panic(err)
	}
	return v
}

// SetGlobalPrefix prefixes every route, e.g. "/api/v1".
func (a *App) SetGlobalPrefix(p string) *App { a.globalPrefix = p; return a }

// Use adds global middleware. It runs for every request, including 404s
// (so CORS preflights and request logging work everywhere).
func (a *App) Use(mw ...Middleware) *App { a.globalMW = append(a.globalMW, mw...); return a }

// UseGlobalGuards adds guards to every route (instances or DI constructors).
func (a *App) UseGlobalGuards(g ...any) *App { a.globalGuards = append(a.globalGuards, g...); return a }

// UseGlobalInterceptors adds interceptors to every route.
func (a *App) UseGlobalInterceptors(i ...any) *App {
	a.globalIcpts = append(a.globalIcpts, i...)
	return a
}

// UseGlobalFilters adds exception filters to every route.
func (a *App) UseGlobalFilters(f ...any) *App {
	a.globalFilters = append(a.globalFilters, f...)
	return a
}

// UseGlobalPipes adds pipes to every typed route.
func (a *App) UseGlobalPipes(p ...any) *App { a.globalPipes = append(a.globalPipes, p...); return a }

// Logger returns the application logger.
func (a *App) Logger() *slog.Logger { return a.logger }

// Routes lists every registered route (available after Init).
func (a *App) Routes() []RouteInfo { return a.routes }

// Init compiles all routes and runs OnApplicationBootstrap hooks. Listen and
// ServeHTTP call it automatically; call it yourself to surface errors early.
func (a *App) Init() error {
	a.initOnce.Do(func() {
		a.initErr = a.init()
		if a.initErr == nil {
			a.ready.Store(true)
		}
	})
	return a.initErr
}

func (a *App) init() error {
	filters, err := resolveAll[ExceptionFilter](a, a.root, a.globalFilters, "filter")
	if err != nil {
		return err
	}
	a.filters = filters
	for _, m := range a.c.ordered {
		for _, ctrl := range m.controllers {
			if err := a.mountController(m, ctrl); err != nil {
				return err
			}
		}
	}
	a.handler = compose(a.globalMW, a.dispatch)
	ctx := context.Background()
	for _, inst := range a.c.instances {
		if h, ok := inst.(OnApplicationBootstrap); ok {
			if err := h.OnApplicationBootstrap(ctx); err != nil {
				return fmt.Errorf("nexgo: OnApplicationBootstrap of %T: %w", inst, err)
			}
		}
	}
	return nil
}

func (a *App) mountController(m *moduleInst, ctrl Controller) error {
	var defs []*routeDef
	r := &Router{routes: &defs}
	ctrl.Routes(r)
	name := reflect.TypeOf(ctrl).String()
	for _, rd := range defs {
		if err := a.compileRoute(m, name, rd); err != nil {
			return fmt.Errorf("nexgo: %s %s %s: %w", name, rd.method, rd.path, err)
		}
	}
	return nil
}

func (a *App) compileRoute(m *moduleInst, ctrlName string, rd *routeDef) error {
	chain := rd.group.chain()
	path := joinPath(a.globalPrefix, rd.group.fullPrefix(), rd.path)

	var mws []Middleware
	guardsRaw := append([]any{}, a.globalGuards...)
	icptRaw := append([]any{}, a.globalIcpts...)
	pipesRaw := append([]any{}, a.globalPipes...)
	var filtersRaw []any // most specific first
	meta := map[string]any{}
	for _, g := range chain {
		mws = append(mws, g.middleware...)
		guardsRaw = append(guardsRaw, g.guards...)
		icptRaw = append(icptRaw, g.interceptors...)
		pipesRaw = append(pipesRaw, g.pipes...)
		filtersRaw = append(append([]any{}, g.filters...), filtersRaw...)
		for k, v := range g.meta {
			meta[k] = v
		}
	}
	mws = append(mws, rd.cfg.middleware...)
	guardsRaw = append(guardsRaw, rd.cfg.guards...)
	icptRaw = append(icptRaw, rd.cfg.interceptors...)
	pipesRaw = append(pipesRaw, rd.cfg.pipes...)
	filtersRaw = append(append([]any{}, rd.cfg.filters...), filtersRaw...)
	for k, v := range rd.cfg.meta {
		meta[k] = v
	}

	guards, err := resolveAll[Guard](a, m, guardsRaw, "guard")
	if err != nil {
		return err
	}
	icpts, err := resolveAll[Interceptor](a, m, icptRaw, "interceptor")
	if err != nil {
		return err
	}
	pipes, err := resolveAll[Pipe](a, m, pipesRaw, "pipe")
	if err != nil {
		return err
	}
	routeFilters, err := resolveAll[ExceptionFilter](a, m, filtersRaw, "filter")
	if err != nil {
		return err
	}

	core, err := buildEndpoint(rd.handler, &buildCtx{pipes: pipes, validate: a.validate})
	if err != nil {
		return err
	}
	// Interceptors: first registered is outermost (global -> controller -> route).
	for i := len(icpts) - 1; i >= 0; i-- {
		ic, next := icpts[i], core
		core = func(c *Ctx) (any, error) { return ic.Intercept(c, next) }
	}

	status := rd.cfg.status
	if status == 0 {
		status = http.StatusOK
		if rd.method == http.MethodPost {
			status = http.StatusCreated
		}
	}
	headers := rd.cfg.headers
	h := func(c *Ctx) error {
		for _, kv := range headers {
			c.rw.Header().Set(kv[0], kv[1])
		}
		for _, g := range guards {
			ok, err := g.CanActivate(c)
			if err != nil {
				return err
			}
			if !ok {
				return Forbidden("Forbidden resource")
			}
		}
		res, err := core(c)
		if err != nil {
			return err
		}
		return writeResult(c, res, status)
	}

	rt := &route{
		path:    path,
		meta:    meta,
		handle:  compose(mws, h),
		filters: append(routeFilters, a.filters...),
	}
	methods := []string{rd.method}
	if rd.method == "ALL" {
		methods = methodNames[:]
	}
	for _, method := range methods {
		if err := a.router.add(method, path, rt); err != nil {
			return err
		}
		a.routes = append(a.routes, RouteInfo{Method: method, Path: path, Controller: ctrlName})
		if !a.quietRoutes {
			a.logger.Info("Mapped route", "method", method, "path", path, "controller", ctrlName)
		}
	}
	return nil
}

type route struct {
	path    string
	meta    map[string]any
	handle  HandlerFunc
	filters []ExceptionFilter
}

func compose(mws []Middleware, h HandlerFunc) HandlerFunc {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

type enhancerKey struct {
	m  *moduleInst
	fn uintptr
}

// resolveAll turns enhancer declarations into instances. Each entry may be an
// instance implementing T, a plain func with T's method signature, or a
// constructor whose dependencies are injected from module m. A constructor
// that is also registered as a provider resolves to that same singleton;
// otherwise it is built once per module and cached.
func resolveAll[T any](a *App, m *moduleInst, raw []any, kind string) ([]T, error) {
	out := make([]T, 0, len(raw))
	for i, item := range raw {
		v, err := resolveOne[T](a, m, item, kind)
		if err != nil {
			return nil, fmt.Errorf("%s at index [%d]: %w", kind, i, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func resolveOne[T any](a *App, m *moduleInst, item any, kind string) (T, error) {
	var zero T
	if v, ok := item.(T); ok {
		return v, nil
	}
	switch fn := item.(type) {
	case func(*Ctx) (bool, error):
		if v, ok := any(GuardFunc(fn)).(T); ok {
			return v, nil
		}
	case func(*Ctx, CallHandler) (any, error):
		if v, ok := any(InterceptorFunc(fn)).(T); ok {
			return v, nil
		}
	case func(*Ctx, error) error:
		if v, ok := any(FilterFunc(fn)).(T); ok {
			return v, nil
		}
	case func(*Ctx, any) error:
		if v, ok := any(PipeFunc(fn)).(T); ok {
			return v, nil
		}
	}
	rv := reflect.ValueOf(item)
	if rv.Kind() != reflect.Func {
		return zero, fmt.Errorf("%T does not implement %s", item, reflect.TypeFor[T]())
	}
	if err := checkCtor(rv); err != nil {
		return zero, err
	}
	outT := rv.Type().Out(0)
	if p := a.c.lookup(m, outT); p != nil && p.state == 2 {
		if v, ok := p.value.Interface().(T); ok {
			return v, nil
		}
	}
	key := enhancerKey{m, rv.Pointer()}
	if cached, ok := a.enhancerCache[key]; ok {
		if v, ok := cached.(T); ok {
			return v, nil
		}
	}
	built, err := a.c.invoke(m, item, kind)
	if err != nil {
		return zero, err
	}
	v, ok := built.Interface().(T)
	if !ok {
		return zero, fmt.Errorf("%s does not implement %s", built.Type(), reflect.TypeFor[T]())
	}
	a.enhancerCache[key] = v
	a.c.track(v)
	return v, nil
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.ready.Load() {
		if err := a.Init(); err != nil {
			a.logger.Error("nexgo: init failed", "err", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
	}
	c := a.pool.Get().(*Ctx)
	c.reset(w, r)
	a.serve(c)
	c.Request = nil
	c.rw.ResponseWriter = nil
	a.pool.Put(c)
}

func (a *App) serve(c *Ctx) {
	defer func() {
		if rec := recover(); rec != nil {
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			a.logger.Error("panic recovered", "panic", rec, "method", c.Request.Method, "path", c.Request.URL.Path,
				"stack", string(debug.Stack()))
			a.handleError(c, a.filters, fmt.Errorf("panic: %v", rec))
		}
	}()
	if err := a.handler(c); err != nil {
		a.handleError(c, a.filters, err)
	}
}

func (a *App) dispatch(c *Ctx) error {
	rt := a.router.find(c.Request.Method, c.Request.URL.Path, &c.params)
	if rt == nil {
		if allow := a.router.allowed(c.Request.URL.Path); len(allow) > 0 {
			c.SetHeader("Allow", strings.Join(allow, ", "))
			return NewHTTPError(http.StatusMethodNotAllowed, "")
		}
		return NotFound("Cannot " + c.Request.Method + " " + c.Request.URL.Path)
	}
	c.route = rt
	if err := rt.handle(c); err != nil {
		a.handleError(c, rt.filters, err)
	}
	return nil
}

func (a *App) handleError(c *Ctx, filters []ExceptionFilter, err error) {
	for _, f := range filters {
		if err = f.Catch(c, err); err == nil {
			return
		}
	}
	a.defaultFilter(c, err)
}

// defaultFilter runs after all other filters: HTTPErrors become their JSON
// body; anything else is logged and becomes a generic 500.
func (a *App) defaultFilter(c *Ctx, err error) {
	var he *HTTPError
	if !errors.As(err, &he) {
		a.logger.Error("unhandled error", "err", err, "method", c.Request.Method, "path", c.Request.URL.Path)
		he = InternalServerError("Internal server error")
	} else if he.Status >= 500 {
		a.logger.Error("server error", "err", err, "method", c.Request.Method, "path", c.Request.URL.Path)
	}
	if c.rw.wroteHeader {
		return // too late to change the response
	}
	_ = c.JSON(he.Status, errorBody{StatusCode: he.Status, Message: he.Message, Error: http.StatusText(he.Status)})
}

// Listen starts the HTTP server and blocks until SIGINT/SIGTERM or a server
// error, then shuts down gracefully running the shutdown lifecycle hooks.
func (a *App) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return a.Serve(ln)
}

// Serve is Listen on an existing listener.
func (a *App) Serve(ln net.Listener) error {
	if err := a.Init(); err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	for _, fn := range a.serverOpts {
		fn(srv)
	}
	a.mu.Lock()
	a.server = srv
	a.mu.Unlock()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	a.logger.Info("NexGo application successfully started", "addr", ln.Addr().String())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case sig := <-sigCh:
		a.logger.Info("shutdown signal received", "signal", sig.String())
		ctx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		return a.shutdown(ctx, sig.String())
	}
}

// Close shuts the application down (server first if running), running
// OnModuleDestroy, BeforeApplicationShutdown and OnApplicationShutdown hooks.
func (a *App) Close(ctx context.Context) error { return a.shutdown(ctx, "") }

func (a *App) shutdown(ctx context.Context, signal string) error {
	var errs []error
	a.shutdownMu.Do(func() {
		insts := a.c.instances
		reverse := func(fn func(any)) {
			for i := len(insts) - 1; i >= 0; i-- {
				fn(insts[i])
			}
		}
		reverse(func(x any) {
			if h, ok := x.(OnModuleDestroy); ok {
				errs = append(errs, h.OnModuleDestroy(ctx))
			}
		})
		reverse(func(x any) {
			if h, ok := x.(BeforeApplicationShutdown); ok {
				errs = append(errs, h.BeforeApplicationShutdown(ctx, signal))
			}
		})
		a.mu.Lock()
		srv := a.server
		a.mu.Unlock()
		if srv != nil {
			errs = append(errs, srv.Shutdown(ctx))
		}
		reverse(func(x any) {
			if h, ok := x.(OnApplicationShutdown); ok {
				errs = append(errs, h.OnApplicationShutdown(ctx, signal))
			}
		})
	})
	return errors.Join(errs...)
}
