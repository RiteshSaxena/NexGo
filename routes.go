package xenon

import (
	"net/http"
	"strings"
)

// Router is what a controller's Routes method receives. Routes are
// declared in code, once, at startup:
//
//	func (c *UsersController) Routes(r *xenon.Router) {
//		r.Prefix("/users")
//		r.UseGuards(NewAuthGuard)
//		r.Get("/", xenon.Respond(c.findAll))
//		r.Get("/:id", xenon.Handle(c.findOne))
//		r.Post("/", xenon.Handle(c.create), Roles("admin"))
//	}
//
// Controller-level settings (Prefix, Use, UseGuards, ...) apply to every route
// of the controller regardless of the order they are called in.
type Router struct {
	parent       *Router
	prefix       string
	middleware   []any
	guards       []any
	interceptors []any
	filters      []any
	pipes        []any
	meta         map[string]any
	tags         []string
	security     *[]string
	routes       *[]*routeDef
}

type routeDef struct {
	method   string
	path     string
	absolute bool // path is used as is, without the global or group prefix
	handler  any
	group    *Router
	cfg      routeConfig
}

type routeConfig struct {
	status       int
	middleware   []any
	guards       []any
	interceptors []any
	filters      []any
	pipes        []any
	meta         map[string]any
	headers      [][2]string
	bodyLimit    int64
	bodyLimitSet bool
	doc          routeDoc
}

// RouteOption configures a single route.
type RouteOption func(*routeConfig)

// HTTPCode sets the success status. Defaults: 201 for POST, 200 otherwise.
func HTTPCode(code int) RouteOption { return func(c *routeConfig) { c.status = code } }

// Guards adds route-scoped guards. Each entry is a Guard, a func(*Ctx) (bool, error),
// or a constructor whose dependencies are injected from the controller's module.
func Guards(g ...any) RouteOption {
	return func(c *routeConfig) { c.guards = append(c.guards, g...) }
}

// Interceptors adds route-scoped interceptors (instances or DI constructors).
func Interceptors(i ...any) RouteOption {
	return func(c *routeConfig) { c.interceptors = append(c.interceptors, i...) }
}

// Filters adds route-scoped exception filters (instances or DI constructors).
func Filters(f ...any) RouteOption {
	return func(c *routeConfig) { c.filters = append(c.filters, f...) }
}

// Pipes adds route-scoped pipes (instances or DI constructors).
func Pipes(p ...any) RouteOption {
	return func(c *routeConfig) { c.pipes = append(c.pipes, p...) }
}

// Middlewares adds route-scoped middleware: Middleware values,
// MiddlewareHandlers, or constructors returning either.
func Middlewares(mw ...any) RouteOption {
	return func(c *routeConfig) { c.middleware = append(c.middleware, mw...) }
}

// Meta attaches metadata readable by guards/interceptors via c.Meta(key).
// Wrap it to build your own route options:
//
//	func Roles(roles ...string) xenon.RouteOption { return xenon.Meta("roles", roles) }
func Meta(key string, value any) RouteOption {
	return func(c *routeConfig) {
		if c.meta == nil {
			c.meta = map[string]any{}
		}
		c.meta[key] = value
	}
}

// BodyLimit overrides the application's maximum request body size for this
// route (see WithMaxBodySize). n <= 0 removes the limit. Larger bodies fail
// with 413 when read.
func BodyLimit(n int64) RouteOption {
	return func(c *routeConfig) { c.bodyLimit, c.bodyLimitSet = n, true }
}

// Header sets a static response header.
func Header(name, value string) RouteOption {
	return func(c *routeConfig) { c.headers = append(c.headers, [2]string{name, value}) }
}

// Compose bundles several options into one.
func Compose(opts ...RouteOption) RouteOption {
	return func(c *routeConfig) {
		for _, o := range opts {
			o(c)
		}
	}
}

// Prefix sets the path prefix for this controller or group.
func (r *Router) Prefix(p string) *Router { r.prefix = p; return r }

// Use adds middleware for every route of this controller or group: Middleware
// values, MiddlewareHandlers, or constructors returning either, with
// dependencies injected from the controller's module.
func (r *Router) Use(mw ...any) *Router {
	r.middleware = append(r.middleware, mw...)
	return r
}

// UseGuards adds guards for every route of this controller or group.
func (r *Router) UseGuards(g ...any) *Router { r.guards = append(r.guards, g...); return r }

// UseInterceptors adds interceptors for every route of this controller or group.
func (r *Router) UseInterceptors(i ...any) *Router {
	r.interceptors = append(r.interceptors, i...)
	return r
}

// UseFilters adds exception filters for every route of this controller or group.
func (r *Router) UseFilters(f ...any) *Router { r.filters = append(r.filters, f...); return r }

// UsePipes adds pipes for every route of this controller or group.
func (r *Router) UsePipes(p ...any) *Router { r.pipes = append(r.pipes, p...); return r }

// Tags sets the OpenAPI tags of every route in this controller or group
// (default: the controller's name without a "Controller" suffix).
func (r *Router) Tags(tags ...string) *Router { r.tags = tags; return r }

// Security documents the OpenAPI security schemes every route in this
// controller or group requires. It only affects the generated document:
// guards enforce access. Guards implementing OpenAPISecurity are documented
// automatically.
func (r *Router) Security(schemes ...string) *Router { r.security = &schemes; return r }

// SetMeta sets metadata for every route of this controller or group.
func (r *Router) SetMeta(key string, value any) *Router {
	if r.meta == nil {
		r.meta = map[string]any{}
	}
	r.meta[key] = value
	return r
}

// Group creates a nested group that inherits this router's prefix and enhancers.
func (r *Router) Group(prefix string, fn func(g *Router)) {
	g := &Router{parent: r, prefix: prefix, routes: r.routes}
	fn(g)
}

// Get registers a GET route (see Handle).
func (r *Router) Get(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodGet, path, h, opts...)
}

// Post registers a POST route (see Handle).
func (r *Router) Post(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodPost, path, h, opts...)
}

// Put registers a PUT route (see Handle).
func (r *Router) Put(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodPut, path, h, opts...)
}

// Patch registers a PATCH route (see Handle).
func (r *Router) Patch(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodPatch, path, h, opts...)
}

// Delete registers a DELETE route (see Handle).
func (r *Router) Delete(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodDelete, path, h, opts...)
}

// Head registers a HEAD route (see Handle).
func (r *Router) Head(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodHead, path, h, opts...)
}

// Options registers a OPTIONS route (see Handle).
func (r *Router) Options(path string, h any, opts ...RouteOption) {
	r.Handle(http.MethodOptions, path, h, opts...)
}

// All registers h for every supported method.
func (r *Router) All(path string, h any, opts ...RouteOption) { r.Handle("ALL", path, h, opts...) }

// Handle registers a route. h may be:
//   - xenon.Handle(fn) / xenon.Respond(fn) — typed handlers (recommended)
//   - func(*xenon.Ctx) error
//   - an http.Handler or func(http.ResponseWriter, *http.Request)
func (r *Router) Handle(method, path string, h any, opts ...RouteOption) {
	rd := &routeDef{method: method, path: path, handler: h, group: r}
	for _, o := range opts {
		o(&rd.cfg)
	}
	*r.routes = append(*r.routes, rd)
}

// Chain accessors walk from the outermost group inwards, so controller-level
// settings come before nested-group settings.

func (r *Router) fullPrefix() string {
	if r == nil {
		return ""
	}
	return joinPath(r.parent.fullPrefix(), r.prefix)
}

func (r *Router) chain() []*Router {
	var out []*Router
	for g := r; g != nil; g = g.parent {
		out = append([]*Router{g}, out...)
	}
	return out
}

func joinPath(parts ...string) string {
	var b strings.Builder
	for _, p := range parts {
		p = strings.Trim(p, "/")
		if p == "" {
			continue
		}
		b.WriteByte('/')
		b.WriteString(p)
	}
	if b.Len() == 0 {
		return "/"
	}
	return b.String()
}
