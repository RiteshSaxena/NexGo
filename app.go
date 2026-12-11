package xenon

import (
	"context"
	"encoding/json/jsontext"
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
	"slices"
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

// StrictDecoder is implemented by a JSONCodec that can reject unknown keys,
// so it can be combined with WithStrictBody. DecodeStrict should fail on a
// key that matches no field. With encoding/json/v2:
//
//	func (myCodec) DecodeStrict(r io.Reader, v any) error {
//		return json.UnmarshalRead(r, v, json.RejectUnknownMembers(true))
//	}
//
// Unknown keys are reported with their path when the error is
// encoding/json/v2's; otherwise the body is reported as malformed.
type StrictDecoder interface {
	DecodeStrict(r io.Reader, v any) error
}

type stdJSON struct{}

// Responses often echo request data (paths, query values) that may not be
// valid UTF-8. Replace bad bytes with U+FFFD rather than failing the response.
var encodeOpts = jsontext.AllowInvalidUTF8(true)

func (stdJSON) Encode(w io.Writer, v any) error { return json.MarshalWrite(w, v, encodeOpts) }
func (stdJSON) Decode(r io.Reader, v any) error { return json.UnmarshalRead(r, v) }

// App is a Xenon application. It implements
// http.Handler, so it plugs into any Go server, test or serverless adapter.
type App struct {
	openapiState
	root    *moduleInst
	c       *container
	router  router
	logger  *slog.Logger
	codec   JSONCodec
	maxBody int64

	validate         bool
	validationStatus int
	strictBody       bool
	strictDecode     func(io.Reader, any) error // set when strictBody
	globalPrefix     string
	globalMW         []any
	globalGuards     []any
	globalIcpts      []any
	globalFilters    []any
	direct           *Router     // routes added on the App itself
	directDefs       []*routeDef // what direct collects
	registered       []Controller
	globalPipes      []any
	shutdownTimeout  time.Duration
	serverOpts       []func(*http.Server)
	quietRoutes      bool

	// Resolved once during Init.
	guards       []Guard
	interceptors []Interceptor
	pipes        []Pipe
	filters      []ExceptionFilter
	groups       map[*Router]*resolvedGroup
	handler      HandlerFunc
	pool         sync.Pool

	initOnce    sync.Once
	initErr     error
	initStarted atomic.Bool
	ready       atomic.Bool

	mu          sync.Mutex
	server      *http.Server
	closing     bool // set by shutdown under mu; Serve refuses to start once it is
	shutdownMu  sync.Once
	shutdownErr error
	shutdownAt  atomic.Pointer[string] // the shutdown step running now, for timeout errors
	closed      chan struct{}
	routes      []RouteInfo
}

// resolvedGroup holds a controller's or group's enhancers, resolved once and
// shared by all of its routes.
// OpenAPI state, filled during Init.
type openapiState struct {
	openapiOpts *OpenAPIOptions
	docs        []docRoute
	routesReady atomic.Bool
	specOnce    sync.Once
	spec        []byte
	specErr     error
}

type resolvedGroup struct {
	middleware   []Middleware
	guards       []Guard
	interceptors []Interceptor
	pipes        []Pipe
	filters      []ExceptionFilter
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

// WithMaxBodySize limits request bodies for every route (default 4 MiB;
// <= 0 disables). Override it per route with BodyLimit.
func WithMaxBodySize(n int64) Option { return func(a *App) { a.maxBody = n } }

// WithoutValidation turns off `validate` struct-tag checks.
func WithoutValidation() Option { return func(a *App) { a.validate = false } }

// WithValidationStatus sets the status of validation failures (default
// 400), such as 422 Unprocessable Entity. It applies to every
// ValidationError whose Status is zero: failed `validate` rules, values of
// the wrong type (in the body, or a param, query or header that can't be
// converted), malformed JSON, unknown body keys under WithStrictBody, and
// ValidationErrors your own code returns.
func WithValidationStatus(status int) Option {
	if status < 400 || status > 599 {
		panic(fmt.Sprintf("xenon: WithValidationStatus(%d): the status must be a 4xx or 5xx code", status))
	}
	return func(a *App) { a.validationStatus = status }
}

// WithStrictBody rejects JSON bodies with keys that match no field of the
// input struct, at any depth, with a ValidationError whose FieldError has
// Rule "unknown" and names the key ("items.0.colour"). Decoding stops at the
// first unknown key, so only that one is reported. It works with the
// built-in JSON codec, or one set with WithJSONCodec that implements
// StrictDecoder; Create fails for any other codec.
func WithStrictBody() Option { return func(a *App) { a.strictBody = true } }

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
//	app, _ := xenon.Create(AppModule, xenon.Override[UserRepository](fakeRepo{}))
func Override[T any](value T) Option {
	return func(a *App) {
		v := reflect.New(reflect.TypeFor[T]()).Elem()
		v.Set(reflect.ValueOf(&value).Elem())
		a.c.overrides[reflect.TypeFor[T]()] = v
	}
}

// New returns an App without modules or dependency injection. Add routes on
// the App itself and register controllers you have built yourself:
//
//	app := xenon.New()
//	app.Get("/health", func(c *xenon.Ctx) error { return c.Text(200, "ok") })
//	app.Post("/users", xenon.Handle(users.Create), xenon.Guards(auth))
//	app.Register(NewOrdersController(db))
//	app.Listen(":3000")
//
// Everything else works as with Create: typed handlers, validation, guards,
// interceptors, pipes, filters, middleware, OpenAPI and lifecycle hooks on
// registered controllers. Enhancers are passed as values; a constructor with
// parameters fails at Init, since there are no providers to inject. New
// panics if the options are inconsistent (Create would return the error).
func New(opts ...Option) *App {
	app, err := Create(Module(ModuleOptions{Name: "App"}), opts...)
	if err != nil {
		panic(err)
	}
	return app
}

// Create builds the dependency graph from the root module, instantiates every
// provider and controller, and runs OnModuleInit hooks.
func Create(root *ModuleDef, opts ...Option) (*App, error) {
	a := &App{
		c:                newContainer(),
		logger:           slog.Default(),
		codec:            stdJSON{},
		maxBody:          4 << 20,
		validate:         true,
		validationStatus: http.StatusBadRequest,
		shutdownTimeout:  10 * time.Second,
		groups:           map[*Router]*resolvedGroup{},
		closed:           make(chan struct{}),
	}
	for _, o := range opts {
		o(a)
	}
	if a.strictBody {
		switch c := a.codec.(type) {
		case stdJSON:
			a.strictDecode = func(r io.Reader, v any) error { return json.UnmarshalRead(r, v, strictDecode) }
		case StrictDecoder:
			a.strictDecode = c.DecodeStrict
		default:
			return nil, fmt.Errorf("xenon: WithStrictBody can't reject unknown keys with the codec set by WithJSONCodec (%T); "+
				"give it a DecodeStrict method (see xenon.StrictDecoder), or drop one of the options", a.codec)
		}
	}
	a.pool.New = func() any { return &Ctx{app: a} }
	a.c.builtins[reflect.TypeFor[*slog.Logger]()] = reflect.ValueOf(a.logger)

	rootInst, err := a.c.build(root)
	if err == nil {
		a.root = rootInst
		err = runOnModuleInit(a.c.instances)
	}
	if err != nil {
		// Release whatever was already built (open pools, files, goroutines).
		ctx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		return nil, errors.Join(err, a.shutdown(ctx, ""))
	}
	return a, nil
}

func runOnModuleInit(insts []any) error {
	ctx := context.Background()
	for _, inst := range insts {
		if h, ok := inst.(OnModuleInit); ok {
			if err := h.OnModuleInit(ctx); err != nil {
				return fmt.Errorf("xenon: OnModuleInit of %T: %w", inst, err)
			}
		}
	}
	return nil
}

// Get returns the provider registered for T.
func Get[T any](a *App) (T, error) {
	var zero T
	v, ok := a.c.find(reflect.TypeFor[T]())
	if !ok {
		return zero, fmt.Errorf("xenon: no provider for %s", reflect.TypeFor[T]())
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

// The setters below configure the application. They must be called before
// Init (which Listen, Serve and the first request trigger); calling them later
// panics, because the routes are already compiled.

// SetGlobalPrefix prefixes every route, e.g. "/api/v1".
func (a *App) SetGlobalPrefix(p string) *App {
	a.mustConfigure("SetGlobalPrefix")
	a.globalPrefix = p
	return a
}

// Use adds global middleware. It runs for every request, including 404s
// (so CORS preflights and request logging work everywhere). Each entry is a
// Middleware, a MiddlewareHandler, or a constructor returning either, whose
// dependencies are resolved in the root module.
func (a *App) Use(mw ...any) *App {
	a.mustConfigure("Use")
	a.globalMW = append(a.globalMW, mw...)
	return a
}

// UseGlobalGuards adds guards to every route (instances or DI constructors
// resolved in the root module).
func (a *App) UseGlobalGuards(g ...any) *App {
	a.mustConfigure("UseGlobalGuards")
	a.globalGuards = append(a.globalGuards, g...)
	return a
}

// UseGlobalInterceptors adds interceptors to every route.
func (a *App) UseGlobalInterceptors(i ...any) *App {
	a.mustConfigure("UseGlobalInterceptors")
	a.globalIcpts = append(a.globalIcpts, i...)
	return a
}

// UseGlobalFilters adds exception filters to every route.
func (a *App) UseGlobalFilters(f ...any) *App {
	a.mustConfigure("UseGlobalFilters")
	a.globalFilters = append(a.globalFilters, f...)
	return a
}

// UseGlobalPipes adds pipes to every typed route.
func (a *App) UseGlobalPipes(p ...any) *App {
	a.mustConfigure("UseGlobalPipes")
	a.globalPipes = append(a.globalPipes, p...)
	return a
}

func (a *App) directRouter() *Router {
	if a.direct == nil {
		a.direct = &Router{routes: &a.directDefs}
	}
	return a.direct
}

// Get adds a GET route on the App itself, outside any controller. It works
// with New and with Create, and like the other setup methods it panics after
// Init. The global prefix, middleware and enhancers apply as usual.
func (a *App) Get(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Get", http.MethodGet, path, h, opts)
}

// Post adds a POST route on the App itself (see Get).
func (a *App) Post(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Post", http.MethodPost, path, h, opts)
}

// Put adds a PUT route on the App itself (see Get).
func (a *App) Put(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Put", http.MethodPut, path, h, opts)
}

// Patch adds a PATCH route on the App itself (see Get).
func (a *App) Patch(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Patch", http.MethodPatch, path, h, opts)
}

// Delete adds a DELETE route on the App itself (see Get).
func (a *App) Delete(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Delete", http.MethodDelete, path, h, opts)
}

// Head adds a HEAD route on the App itself (see Get).
func (a *App) Head(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Head", http.MethodHead, path, h, opts)
}

// Options adds an OPTIONS route on the App itself (see Get).
func (a *App) Options(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Options", http.MethodOptions, path, h, opts)
}

// All adds a route for every method on the App itself (see Get).
func (a *App) All(path string, h any, opts ...RouteOption) *App {
	return a.addRoute("All", "ALL", path, h, opts)
}

// Handle adds a route for method on the App itself. h takes the same forms
// as Router.Handle.
func (a *App) Handle(method, path string, h any, opts ...RouteOption) *App {
	return a.addRoute("Handle", method, path, h, opts)
}

func (a *App) addRoute(caller, method, path string, h any, opts []RouteOption) *App {
	a.mustConfigure(caller)
	a.directRouter().Handle(method, path, h, opts...)
	return a
}

// Group adds routes under a common prefix on the App itself. Inside fn, the
// Router's Use, UseGuards and other methods apply to the group only.
func (a *App) Group(prefix string, fn func(g *Router)) *App {
	a.mustConfigure("Group")
	a.directRouter().Group(prefix, fn)
	return a
}

// Register mounts controllers you have built yourself, without dependency
// injection. Their lifecycle hooks (OnModuleInit and the rest) run like
// those of injected controllers. Register panics after Init.
func (a *App) Register(ctrls ...Controller) *App {
	a.mustConfigure("Register")
	a.registered = append(a.registered, ctrls...)
	return a
}

func (a *App) mustConfigure(method string) {
	if a.initStarted.Load() {
		panic("xenon: " + method + " called after the application was initialized; " +
			"configure the app before Init, Listen, Serve or the first request")
	}
}

// Logger returns the application logger.
func (a *App) Logger() *slog.Logger { return a.logger }

// Routes lists every registered route (available after Init).
func (a *App) Routes() []RouteInfo { return a.routes }

// Init compiles all routes and runs OnApplicationBootstrap hooks. Listen and
// ServeHTTP call it automatically; call it yourself to surface errors early.
func (a *App) Init() error {
	a.initOnce.Do(func() {
		a.initStarted.Store(true)
		a.initErr = a.init()
		if a.initErr == nil {
			a.ready.Store(true)
		}
	})
	return a.initErr
}

func (a *App) init() error {
	before := len(a.c.instances)
	// Global enhancers resolve once, in the root module's scope.
	globalMW, err := resolveAll[Middleware](a, a.root, a.globalMW, "global middleware")
	if err != nil {
		return err
	}
	if a.guards, err = resolveAll[Guard](a, a.root, a.globalGuards, "global guard"); err != nil {
		return err
	}
	if a.interceptors, err = resolveAll[Interceptor](a, a.root, a.globalIcpts, "global interceptor"); err != nil {
		return err
	}
	if a.pipes, err = resolveAll[Pipe](a, a.root, a.globalPipes, "global pipe"); err != nil {
		return err
	}
	if a.filters, err = resolveAll[ExceptionFilter](a, a.root, a.globalFilters, "global filter"); err != nil {
		return err
	}
	for _, m := range a.c.ordered {
		for _, ctrl := range m.controllers {
			if err := a.mountController(m, ctrl); err != nil {
				return err
			}
		}
	}
	for _, ctrl := range a.registered {
		a.c.track(ctrl) // for its lifecycle hooks
		if err := a.mountController(a.root, ctrl); err != nil {
			return err
		}
	}
	for _, rd := range a.directDefs {
		if err := a.compileRoute(a.root, "App", rd); err != nil {
			return fmt.Errorf("xenon: App %s %s: %w", rd.method, rd.path, err)
		}
	}
	a.routesReady.Store(true) // app.OpenAPI() works from here on, even inside Init
	if a.openapiOpts != nil {
		if err := a.mountOpenAPI(); err != nil {
			return err
		}
	}
	a.handler = compose(globalMW, a.dispatch)
	// Enhancers built from constructors during Init missed Create's
	// OnModuleInit pass; give them theirs before bootstrap.
	if err := runOnModuleInit(a.c.instances[before:]); err != nil {
		return err
	}
	ctx := context.Background()
	for _, inst := range a.c.instances {
		if h, ok := inst.(OnApplicationBootstrap); ok {
			if err := h.OnApplicationBootstrap(ctx); err != nil {
				return fmt.Errorf("xenon: OnApplicationBootstrap of %T: %w", inst, err)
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
			return fmt.Errorf("xenon: %s %s %s: %w", name, rd.method, rd.path, err)
		}
	}
	return nil
}

func (a *App) compileRoute(m *moduleInst, ctrlName string, rd *routeDef) error {
	chain := rd.group.chain()
	path := joinPath(a.globalPrefix, rd.group.fullPrefix(), rd.path)
	if rd.absolute {
		path = rd.path
	}

	// Order: global -> controller -> nested groups -> route. Filters run in
	// the opposite order (most specific first).
	var mws []Middleware
	guards := append([]Guard{}, a.guards...)
	icpts := append([]Interceptor{}, a.interceptors...)
	pipes := append([]Pipe{}, a.pipes...)
	var filters []ExceptionFilter
	meta := map[string]any{}
	doc := rd.cfg.doc
	var groupTags []string
	var groupSecurity *[]string
	for _, g := range chain {
		if g.tags != nil {
			groupTags = g.tags
		}
		if g.security != nil {
			groupSecurity = g.security
		}
		rg, err := a.resolveGroup(m, g)
		if err != nil {
			return err
		}
		mws = append(mws, rg.middleware...)
		guards = append(guards, rg.guards...)
		icpts = append(icpts, rg.interceptors...)
		pipes = append(pipes, rg.pipes...)
		filters = append(append([]ExceptionFilter{}, rg.filters...), filters...)
		for k, v := range g.meta {
			meta[k] = v
		}
	}
	rg, err := resolveSet(a, m, rd.cfg.middleware, rd.cfg.guards, rd.cfg.interceptors, rd.cfg.pipes, rd.cfg.filters)
	if err != nil {
		return err
	}
	mws = append(mws, rg.middleware...)
	guards = append(guards, rg.guards...)
	icpts = append(icpts, rg.interceptors...)
	pipes = append(pipes, rg.pipes...)
	filters = append(append([]ExceptionFilter{}, rg.filters...), filters...)
	for k, v := range rd.cfg.meta {
		meta[k] = v
	}

	core, err := buildEndpoint(rd.handler, &buildCtx{pipes: pipes, validate: a.validate, validationStatus: a.validationStatus})
	if err != nil {
		return err
	}
	// Documentation: tags and security from the innermost group unless the
	// route sets its own; guards that declare a scheme add it.
	if doc.tags == nil {
		doc.tags = groupTags
	}
	security := doc.security
	if security == nil {
		security = groupSecurity
	}
	if security == nil {
		var names []string
		for _, gd := range guards {
			if s, ok := gd.(OpenAPISecurity); ok && !slices.Contains(names, s.OpenAPISecurity()) {
				names = append(names, s.OpenAPISecurity())
			}
		}
		if names != nil {
			security = &names
		}
	}
	var inT, outT reflect.Type
	if et, ok := rd.handler.(endpointTypes); ok {
		inT, outT = et.types()
	}
	if inT != nil && inT.Kind() == reflect.Struct {
		if err := checkParams(inT, path); err != nil {
			return err
		}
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
	// Static headers are canonicalized once; each value is a shared,
	// full-capacity slice, so assigning it never allocates.
	type staticHeader struct {
		key  string
		vals []string
	}
	headers := make([]staticHeader, len(rd.cfg.headers))
	for i, kv := range rd.cfg.headers {
		headers[i] = staticHeader{http.CanonicalHeaderKey(kv[0]), []string{kv[1]}[:1:1]}
	}
	h := func(c *Ctx) error {
		if len(headers) > 0 {
			hdr := c.rw.Header()
			for _, sh := range headers {
				hdr[sh.key] = sh.vals
			}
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

	maxBody := a.maxBody
	if rd.cfg.bodyLimitSet {
		maxBody = rd.cfg.bodyLimit
	}
	rt := &route{
		path:    path,
		meta:    meta,
		handle:  compose(mws, h),
		filters: append(filters, a.filters...),
		maxBody: maxBody,
	}
	methods := []string{rd.method}
	if rd.method == "ALL" {
		methods = methodNames[:]
	}
	for _, method := range methods {
		if err := a.router.add(method, path, rt); err != nil {
			return err
		}
		if !doc.hidden && (rd.method != "ALL" || (method != http.MethodHead && method != http.MethodOptions)) {
			a.docs = append(a.docs, docRoute{
				method: method, path: path, controller: ctrlName, in: inT, out: outT,
				raw: outT == nil, status: status, guarded: len(guards) > 0, security: security, doc: doc,
			})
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
	maxBody int64
}

// resolveGroup resolves a controller's or group's enhancers once; every route
// in it shares the same instances.
func (a *App) resolveGroup(m *moduleInst, g *Router) (*resolvedGroup, error) {
	if rg, ok := a.groups[g]; ok {
		return rg, nil
	}
	rg, err := resolveSet(a, m, g.middleware, g.guards, g.interceptors, g.pipes, g.filters)
	if err != nil {
		return nil, err
	}
	a.groups[g] = rg
	return rg, nil
}

func resolveSet(a *App, m *moduleInst, mws, guards, icpts, pipes, filters []any) (*resolvedGroup, error) {
	var rg resolvedGroup
	var err error
	if rg.middleware, err = resolveAll[Middleware](a, m, mws, "middleware"); err != nil {
		return nil, err
	}
	if rg.guards, err = resolveAll[Guard](a, m, guards, "guard"); err != nil {
		return nil, err
	}
	if rg.interceptors, err = resolveAll[Interceptor](a, m, icpts, "interceptor"); err != nil {
		return nil, err
	}
	if rg.pipes, err = resolveAll[Pipe](a, m, pipes, "pipe"); err != nil {
		return nil, err
	}
	if rg.filters, err = resolveAll[ExceptionFilter](a, m, filters, "filter"); err != nil {
		return nil, err
	}
	return &rg, nil
}

// checkParams rejects param tags that name no parameter of the route path:
// such a field would silently stay empty on every request.
func checkParams(in reflect.Type, path string) error {
	var have []string
	for _, seg := range strings.Split(path, "/") {
		if seg != "" && (seg[0] == ':' || seg[0] == '*') {
			name := seg[1:]
			if seg[0] == '*' && name == "" {
				name = "*"
			}
			have = append(have, name)
		}
	}
	for _, p := range paramNames(in) {
		if !slices.Contains(have, p[1]) {
			list := "none"
			if len(have) > 0 {
				list = ":" + strings.Join(have, ", :")
			}
			return fmt.Errorf("input field %s.%s has param:%q but the path has no :%s (it has %s)", in, p[0], p[1], p[1], list)
		}
	}
	return nil
}

func compose(mws []Middleware, h HandlerFunc) HandlerFunc {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// resolveAll turns enhancer declarations into instances. Each entry may be an
// instance implementing T, a plain func with T's method signature, or a
// constructor whose dependencies are injected from module m. A constructor
// whose type is also registered as a provider resolves to that singleton;
// otherwise it is called once per declaration. (Declarations are resolved
// once per controller, group or route, never per request, and never cached by
// function pointer: closures from one factory share a code pointer.)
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

// asEnhancer converts v to T: directly, or from a MiddlewareHandler when T
// is Middleware.
func asEnhancer[T any](v any) (T, bool) {
	if t, ok := v.(T); ok {
		return t, true
	}
	if h, ok := v.(MiddlewareHandler); ok {
		t, ok := any(Middleware(h.Wrap)).(T)
		return t, ok
	}
	var zero T
	return zero, false
}

func resolveOne[T any](a *App, m *moduleInst, item any, kind string) (T, error) {
	var zero T
	if v, ok := asEnhancer[T](item); ok {
		return v, nil
	}
	switch fn := item.(type) {
	case func(HandlerFunc) HandlerFunc:
		if v, ok := any(Middleware(fn)).(T); ok {
			return v, nil
		}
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
	p, err := a.c.lookup(m, outT)
	if err != nil {
		return zero, err
	}
	if p != nil && p.state == 2 {
		if v, ok := asEnhancer[T](p.value.Interface()); ok {
			return v, nil
		}
	}
	built, err := a.c.invoke(m, item, kind)
	if err != nil {
		return zero, err
	}
	v, ok := asEnhancer[T](built.Interface())
	if !ok {
		return zero, fmt.Errorf("%s does not implement %s", built.Type(), reflect.TypeFor[T]())
	}
	a.c.track(built.Interface())
	return v, nil
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.ready.Load() {
		if err := a.Init(); err != nil {
			a.logger.Error("xenon: init failed", "err", err)
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
	}
	c := a.pool.Get().(*Ctx)
	c.reset(w, r)
	a.serve(c)
	a.release(c)
}

func (a *App) release(c *Ctx) {
	c.Request = nil
	c.rw.ResponseWriter = nil
	a.pool.Put(c)
}

func (a *App) serve(c *Ctx) {
	// Panics inside a route are recovered in runRoute (so route filters see
	// them); this catches panics in global middleware.
	defer func() {
		if rec := recover(); rec != nil {
			a.handleError(c, a.filters, a.recovered(c, rec))
		}
	}()
	if err := a.handler(c); err != nil {
		a.handleError(c, a.filters, err)
	}
}

func (a *App) recovered(c *Ctx, rec any) error {
	if rec == http.ErrAbortHandler {
		panic(rec) // let net/http abort the connection
	}
	a.logger.Error("panic recovered", "panic", rec, "method", c.Request.Method, "path", c.Request.URL.Path,
		"stack", string(debug.Stack()))
	return fmt.Errorf("panic: %v", rec)
}

func (a *App) runRoute(c *Ctx, rt *route) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = a.recovered(c, rec)
		}
	}()
	return rt.handle(c)
}

func (a *App) dispatch(c *Ctx) error {
	r := c.Request
	// Route on the escaped path when it differs (e.g. %2F inside a param),
	// so an encoded slash stays within its segment.
	path, escaped := r.URL.Path, false
	if r.URL.RawPath != "" {
		path, escaped = r.URL.RawPath, true
	}
	c.params.escaped = escaped
	rt := a.router.find(r.Method, path, &c.params)
	if rt == nil {
		if allow := a.router.allowed(path, escaped); len(allow) > 0 {
			c.SetHeader("Allow", strings.Join(allow, ", "))
			if r.Method == http.MethodOptions {
				return c.NoContent(http.StatusNoContent)
			}
			return NewHTTPError(http.StatusMethodNotAllowed, "")
		}
		return NotFound("Cannot " + r.Method + " " + r.URL.Path)
	}
	if escaped {
		c.params.unescape()
	}
	c.route = rt
	if rt.maxBody > 0 && hasBody(r) {
		// Pass the underlying writer so net/http can close the connection
		// after an oversized body.
		r.Body = http.MaxBytesReader(c.rw.ResponseWriter, r.Body, rt.maxBody)
	}
	if err := a.runRoute(c, rt); err != nil {
		a.handleError(c, rt.filters, err)
	}
	return nil
}

func (a *App) handleError(c *Ctx, filters []ExceptionFilter, err error) {
	if ve, ok := err.(*ValidationError); ok && ve.Status == 0 {
		ve.Status = a.validationStatus // filters see the status that will be sent
	}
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
		if tooBig := (*http.MaxBytesError)(nil); errors.As(err, &tooBig) {
			he = NewHTTPError(http.StatusRequestEntityTooLarge, "") // a raw handler hit the body limit
		} else {
			a.logger.Error("unhandled error", "err", err, "method", c.Request.Method, "path", c.Request.URL.Path)
			he = InternalServerError("Internal server error")
		}
	} else if he.Status >= 500 {
		a.logger.Error("server error", "err", err, "method", c.Request.Method, "path", c.Request.URL.Path)
	}
	if c.rw.wroteHeader {
		return // too late to change the response
	}
	text := http.StatusText(he.Status)
	if err := c.JSON(he.Status, errorBody{StatusCode: he.Status, Message: he.Message, Error: text}); err != nil {
		// The codec could not encode the message; never drop the response.
		a.logger.Error("encoding error response", "err", err)
		_ = c.blob(he.Status, jsonContentType, fmt.Appendf(nil, `{"statusCode":%d,"message":%q,"error":%q}`, he.Status, text, text))
	}
}

// Signal registration, replaceable in tests.
var (
	notifySignals = func(c chan<- os.Signal) { signal.Notify(c, os.Interrupt, syscall.SIGTERM) }
	stopSignals   = func(c chan<- os.Signal) { signal.Stop(c) }
)

// Listen starts the HTTP server and blocks until SIGINT/SIGTERM or a server
// error, then shuts down gracefully running the shutdown lifecycle hooks.
func (a *App) Listen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return a.Serve(ln)
}

// Serve is Listen on an existing listener. After Close it closes ln and
// returns http.ErrServerClosed without serving.
func (a *App) Serve(ln net.Listener) error {
	if a.isClosing() {
		ln.Close()
		return http.ErrServerClosed
	}
	if err := a.Init(); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		return errors.Join(err, a.shutdown(ctx, ""))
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
	if a.closing { // Close ran while Init was running
		a.mu.Unlock()
		ln.Close()
		return http.ErrServerClosed
	}
	a.server = srv
	a.mu.Unlock()

	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(ln) }()
	a.logger.Info("Xenon application successfully started", "addr", ln.Addr().String())

	sigCh := make(chan os.Signal, 1)
	notifySignals(sigCh)
	defer stopSignals(sigCh)

	select {
	case err := <-errCh:
		ctx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		if errors.Is(err, http.ErrServerClosed) {
			// Either app.Close is running (shutdown waits for it and returns
			// its result) or the *http.Server was closed directly (shutdown
			// runs the hooks now).
			return a.shutdown(ctx, "")
		}
		// The server failed: still run the shutdown hooks.
		return errors.Join(err, a.shutdown(ctx, ""))
	case sig := <-sigCh:
		// Unregister now, so a second Ctrl-C gets the default behaviour and
		// ends the process even if a shutdown hook hangs.
		stopSignals(sigCh)
		a.logger.Info("shutdown signal received; send it again to exit immediately", "signal", sig.String())
		ctx, cancel := context.WithTimeout(context.Background(), a.shutdownTimeout)
		defer cancel()
		return a.shutdown(ctx, sig.String())
	}
}

// Close shuts the application down, running OnModuleDestroy and
// BeforeApplicationShutdown hooks, stopping the server if it is running, then
// running OnApplicationShutdown hooks. It is safe to call more than once and
// from any goroutine. Every call returns once shutdown has finished or ctx
// is done, whichever comes first; in the second case the error wraps
// ctx.Err() and the remaining hooks keep running in the background. The
// first call's ctx bounds the shutdown itself: when it ends, the server is
// closed. A later call's ctx only bounds how long that call waits.
func (a *App) Close(ctx context.Context) error { return a.shutdown(ctx, "") }

func (a *App) isClosing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closing
}

func (a *App) shutdown(ctx context.Context, signal string) error {
	first := false // this call started the shutdown, so its ctx is the one the hooks got
	a.shutdownMu.Do(func() {
		first = true
		a.mu.Lock()
		a.closing = true
		a.mu.Unlock()
		go a.runShutdown(ctx, signal)
	})
	select {
	case <-a.closed: // finished: report its result even if ctx is done too
		return a.shutdownErr
	default:
	}
	select {
	case <-a.closed:
		return a.shutdownErr
	case <-ctx.Done():
	}
	// The remaining steps see the same done context. Give those that respect
	// it a moment to return, so their real errors are reported.
	select {
	case <-a.closed:
		return a.shutdownErr
	case <-time.After(shutdownGrace):
	}
	step := "starting"
	if s := a.shutdownAt.Load(); s != nil {
		step = *s
	}
	if !first {
		// A later caller only stops waiting; the shutdown keeps the time the
		// first caller gave it.
		return fmt.Errorf("xenon: stopped waiting for shutdown, still %s: %w", step, ctx.Err())
	}
	// The shutdown's own time is up and something is stuck. Don't let it hang
	// the caller (or the process, when Serve is shutting down after a
	// signal), and stop serving requests even though the steps before the
	// server's shutdown haven't finished.
	a.mu.Lock()
	srv := a.server
	a.mu.Unlock()
	if srv != nil {
		srv.Close()
	}
	return fmt.Errorf("xenon: shutdown did not finish in time, still %s: %w", step, ctx.Err())
}

// shutdownGrace is how long a timed-out shutdown waits for steps to notice
// their context is done before giving up on them.
const shutdownGrace = 100 * time.Millisecond

func (a *App) setShutdownStep(s string) { a.shutdownAt.Store(&s) }

// runHook calls a shutdown hook, turning a panic into an error. Shutdown runs
// on its own goroutine, where nobody else could recover it: a panic would
// end the process and skip the remaining hooks.
func runHook(x any, name string, fn func() error) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("xenon: %T.%s panicked: %v", x, name, rec)
		}
	}()
	return fn()
}

// runShutdown runs the shutdown sequence once, then closes a.closed.
func (a *App) runShutdown(ctx context.Context, signal string) {
	defer close(a.closed)
	var errs []error
	insts := a.c.instances
	reverse := func(fn func(any)) {
		for i := len(insts) - 1; i >= 0; i-- {
			fn(insts[i])
		}
	}
	a.setShutdownStep("running OnModuleDestroy hooks (one may be ignoring its context)")
	reverse(func(x any) {
		if h, ok := x.(OnModuleDestroy); ok {
			errs = append(errs, runHook(x, "OnModuleDestroy", func() error { return h.OnModuleDestroy(ctx) }))
		}
	})
	a.setShutdownStep("running BeforeApplicationShutdown hooks (one may be ignoring its context)")
	reverse(func(x any) {
		if h, ok := x.(BeforeApplicationShutdown); ok {
			errs = append(errs, runHook(x, "BeforeApplicationShutdown", func() error { return h.BeforeApplicationShutdown(ctx, signal) }))
		}
	})
	a.mu.Lock()
	srv := a.server
	a.mu.Unlock()
	if srv != nil {
		a.setShutdownStep("waiting for in-flight requests")
		if err := srv.Shutdown(ctx); err != nil {
			srv.Close() // Shutdown leaves the busy connections open when ctx ends
			errs = append(errs, fmt.Errorf("xenon: in-flight requests did not finish in time and their connections were closed: %w", err))
		}
	}
	a.setShutdownStep("running OnApplicationShutdown hooks (one may be ignoring its context)")
	reverse(func(x any) {
		if h, ok := x.(OnApplicationShutdown); ok {
			errs = append(errs, runHook(x, "OnApplicationShutdown", func() error { return h.OnApplicationShutdown(ctx, signal) }))
		}
	})
	a.shutdownErr = errors.Join(errs...)
}
