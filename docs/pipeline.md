# Request pipeline

Between the router and your handler, a request can pass through
**middleware**, **guards**, **interceptors** and **pipes**. Errors from any
step go to **exception filters** ([Error handling](errors.md)).

## Execution order

```text
request
  │
  ├─ global middleware            app.Use(...)              runs for every request, even 404s
  ├─ routing
  ├─ controller/group middleware  r.Use(...)
  ├─ route middleware             nexgo.Middlewares(...)
  ├─ guards                       global → controller → group → route
  ├─ interceptors (before)        global → controller → group → route
  │    ├─ bind input → validate → Validate() → pipes      (typed handlers only)
  │    └─ handler
  ├─ interceptors (after)         route → group → controller → global
  └─ write the result
errors at any step → exception filters (route → group → controller → global → default)
```

Every chain is assembled once at startup. At request time each layer is a
single function call.

## Where to apply them

| Scope | Middleware | Guards | Interceptors | Pipes | Filters |
|---|---|---|---|---|---|
| Application | `app.Use` | `app.UseGlobalGuards` | `app.UseGlobalInterceptors` | `app.UseGlobalPipes` | `app.UseGlobalFilters` |
| Controller or group | `r.Use` | `r.UseGuards` | `r.UseInterceptors` | `r.UsePipes` | `r.UseFilters` |
| Single route | `nexgo.Middlewares` | `nexgo.Guards` | `nexgo.Interceptors` | `nexgo.Pipes` | `nexgo.Filters` |

## Injecting dependencies

Middleware, guards, interceptors, pipes and filters can each be given in
three forms:

```go
r.UseGuards(
	&APIKeyGuard{key: "..."},                                   // 1. an instance
	func(c *nexgo.Ctx) (bool, error) { return true, nil },      // 2. a plain function
	NewAuthGuard,                                               // 3. a constructor
)
```

A **constructor** is called with dependencies from the controller's module,
just like a provider. For global enhancers, dependencies come from the root
module.

```go
type AuthGuard struct {
	tokens *TokenService
}

func NewAuthGuard(tokens *TokenService) *AuthGuard { return &AuthGuard{tokens: tokens} }
```

- If the constructor's type is also registered as a provider visible from that module, the existing provider instance is used.
- Otherwise the constructor runs once for each place it is declared. `r.UseGuards(NewAuthGuard)` on a controller builds one instance shared by that controller's routes. Global enhancers are built once, in the root module.
- These instances are shared across concurrent requests, so keep them stateless or make them goroutine-safe.
- They receive every lifecycle hook, `OnModuleInit` included. It runs during `Init`, before `OnApplicationBootstrap`.

Because each declaration gets its own instance, a factory that returns a
configured constructor works as expected:

```go
func RoleGuard(role string) func(*Users) *roleGuard {
	return func(u *Users) *roleGuard { return &roleGuard{users: u, role: role} }
}

r.Get("/admin", h, nexgo.Guards(RoleGuard("admin")))
r.Get("/staff", h, nexgo.Guards(RoleGuard("staff"))) // a separate guard
```

For middleware, the constructor returns either a `nexgo.Middleware` or a
type with a `Wrap` method (`nexgo.MiddlewareHandler`):

```go
type RateLimit struct{ store *redis.Client }

func NewRateLimit(store *redis.Client) *RateLimit { return &RateLimit{store: store} }

func (m *RateLimit) Wrap(next nexgo.HandlerFunc) nexgo.HandlerFunc {
	return func(c *nexgo.Ctx) error {
		if !m.allow(c) {
			return nexgo.NewHTTPError(429, "slow down")
		}
		return next(c)
	}
}

app.Use(NewRateLimit)            // dependencies from the root module
r.Use(NewRateLimit)              // or from the controller's module
```

## Middleware

```go
type Middleware func(next nexgo.HandlerFunc) nexgo.HandlerFunc
```

Middleware runs before guards and wraps everything after it. It suits
cross-cutting concerns that don't depend on which route matched: logging,
CORS, request IDs, compression, rate limiting.

```go
func Timing() nexgo.Middleware {
	return func(next nexgo.HandlerFunc) nexgo.HandlerFunc {
		return func(c *nexgo.Ctx) error {
			start := time.Now()
			err := next(c)
			metrics.Observe(c.RoutePath(), time.Since(start))
			return err
		}
	}
}
```

Global middleware (`app.Use`) wraps routing itself, so it also sees 404s,
405s and CORS preflight requests. Route-level errors are handled by their
filters before global middleware sees them. Errors returned by global
middleware go to the global filters.

### Built-in middleware

| | |
|---|---|
| `nexgo.RequestLogger()` | One structured log line per request: method, path, status and duration. 5xx responses are logged at error level. |
| `nexgo.RequestID()` | Reuses an incoming `X-Request-Id` or generates one, sets it on the response, and stores it as `c.Get("requestId")`. |
| `nexgo.CORS(nexgo.CORSOptions{...})` | CORS headers and preflight responses. |

```go
app.Use(
	nexgo.RequestID(),
	nexgo.RequestLogger(),
	nexgo.CORS(nexgo.CORSOptions{
		Origins:          []string{"https://app.example.com"},
		Headers:          []string{"Authorization", "Content-Type"},
		AllowCredentials: true,
		MaxAge:           time.Hour,
	}),
)
```

`CORSOptions` defaults: any origin (`*`), methods
`GET, HEAD, PUT, PATCH, POST, DELETE`, and requested headers echoed back.
Register CORS with `app.Use` so it can answer preflight `OPTIONS` requests
for any path.

`AllowCredentials` requires an explicit `Origins` list. Combining it with
the `*` default would let any site make credentialed requests, so `CORS`
panics at startup instead.

### Standard `net/http` middleware

Wrap any `func(http.Handler) http.Handler` with `nexgo.FromHTTP`:

```go
app.Use(nexgo.FromHTTP(gziphandler.GzipHandler))
```

The wrapped handler gets its own `*nexgo.Ctx`, so middleware that keeps
running the handler after it has answered (such as `http.TimeoutHandler`)
can't interfere with later requests. If the middleware never calls the
handler, or answers before the handler starts, the rest of the pipeline is
skipped.

Errors from the rest of the pipeline (404, 405, guard rejections, handler
errors, panics) are turned into responses by the exception filters *inside*
the wrapped handler, so the `net/http` middleware sees the real status and
body. Middleware registered outside the `FromHTTP` layer still sees the
matched route, params, status and response size, but not the error value.
`http.Flusher`, `http.Hijacker` and `io.ReaderFrom` pass through, so
server-sent events and WebSockets work behind it. After a hijack,
`c.StatusCode()` reports `101`, with or without `FromHTTP`.

The adapter allocates a little per request. Prefer native middleware on hot paths.

## Guards

A guard decides whether a request may continue. Use guards for
authentication and authorization.

```go
type Guard interface {
	CanActivate(c *nexgo.Ctx) (bool, error)
}
```

- Return `true, nil` to continue.
- Return `false, nil` to reject with `403 {"message":"Forbidden resource"}`.
- Return an error to reject with that error, for example `nexgo.Unauthorized("invalid token")` for a 401.

Guards run in order, and the first rejection stops the request. A guard
typically stores what it learned for later steps:

```go
func (g *AuthGuard) CanActivate(c *nexgo.Ctx) (bool, error) {
	token, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	if !ok {
		return false, nexgo.Unauthorized("missing bearer token")
	}
	user, err := g.tokens.Verify(c.Context(), token)
	if err != nil {
		return false, nexgo.Unauthorized("invalid token")
	}
	c.Set("user", user)
	return true, nil
}

// later, in a handler:
user, _ := nexgo.Local[*User](ctx, "user")
```

### Route metadata

Guards often need to know something about the route, such as which roles
may call it. Attach metadata with `nexgo.Meta` (per route) or `r.SetMeta`
(per controller or group), and read it with `c.Meta`. Route values override
group values, which override controller values.

```go
func Roles(roles ...string) nexgo.RouteOption { return nexgo.Meta("roles", roles) }

var RolesGuard = nexgo.GuardFunc(func(c *nexgo.Ctx) (bool, error) {
	required, _ := c.Meta("roles").([]string)
	if len(required) == 0 {
		return true, nil
	}
	user, ok := nexgo.Local[*User](c, "user")
	return ok && slices.Contains(required, user.Role), nil
})

r.UseGuards(NewAuthGuard, RolesGuard)
r.Delete("/:id", nexgo.Handle(c.remove), Roles("admin"))
```

## Interceptors

An interceptor wraps the handler. It can run code before and after it, change
the result, translate errors, or skip the handler entirely.

```go
type Interceptor interface {
	Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error)
}
```

`next(c)` runs the rest of the chain and returns the handler's result
*before* it is serialized. Input binding and validation happen inside
`next`, so their errors come back through interceptors too.

**Wrap every response in an envelope:**

```go
type Envelope struct{}

func (Envelope) Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
	res, err := next(c)
	if err != nil {
		return nil, err
	}
	return map[string]any{"data": res}, nil
}
```

**Cache responses (skipping the handler):**

```go
func (i *CacheInterceptor) Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
	key := c.Request.URL.String()
	if v, ok := i.cache.Get(key); ok {
		return v, nil
	}
	res, err := next(c)
	if err == nil {
		i.cache.Set(key, res)
	}
	return res, err
}
```

**Time the handler:**

```go
var Timing = nexgo.InterceptorFunc(func(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
	start := time.Now()
	res, err := next(c)
	c.SetHeader("X-Response-Time", time.Since(start).String())
	return res, err
})
```

Interceptors only see results of typed handlers. For raw handlers that write
the response themselves, the result is opaque.

## Pipes

Pipes transform or check a typed handler's input after binding and
validation. They receive a pointer to the input struct, so they can modify
it in place.

```go
type Pipe interface {
	Transform(c *nexgo.Ctx, value any) error
}
```

```go
// Normalize emails everywhere they appear.
var NormalizeEmail = nexgo.PipeFunc(func(c *nexgo.Ctx, v any) error {
	if dto, ok := v.(interface{ NormalizeEmail() }); ok {
		dto.NormalizeEmail()
	}
	return nil
})

func (d *CreateUserDto) NormalizeEmail() { d.Email = strings.ToLower(strings.TrimSpace(d.Email)) }
```

Pipes with dependencies can do checks that validation tags can't:

```go
type UniqueEmailPipe struct{ users *UsersRepository }

func NewUniqueEmailPipe(users *UsersRepository) *UniqueEmailPipe { return &UniqueEmailPipe{users} }

func (p *UniqueEmailPipe) Transform(c *nexgo.Ctx, v any) error {
	dto, ok := v.(*CreateUserDto)
	if !ok {
		return nil
	}
	if taken, err := p.users.EmailExists(c.Context(), dto.Email); err != nil {
		return err
	} else if taken {
		return nexgo.Conflict("email already registered")
	}
	return nil
}

r.Post("/", nexgo.Handle(c.create), nexgo.Pipes(NewUniqueEmailPipe))
```

Pipes only run for `nexgo.Handle` routes, the ones that have an input struct.
