# NexGo API cheat sheet

Import: `github.com/riteshsaxena/nexgo`; tests: `github.com/riteshsaxena/nexgo/nexgotest`.
Full docs: `go doc -all github.com/riteshsaxena/nexgo`.

## Application

```go
app, err := nexgo.Create(root *nexgo.ModuleDef, opts ...nexgo.Option) // builds providers, runs OnModuleInit
app := nexgo.New(opts...)                  // no modules or DI; panics on inconsistent options
app.Get/Post/Put/Patch/Delete/Head/Options/All(path, h, opts...) // routes on the app (New or Create)
app.Handle(method, path, h, opts...); app.Group(prefix, func(g *nexgo.Router){...})
app.Register(ctrls ...nexgo.Controller)    // controller values you built; hooks still run
app.SetGlobalPrefix("/api")
app.Use(mw ...any)                         // Middleware, MiddlewareHandler, or constructor
app.UseGlobalGuards(g ...any)              // instance, func, or constructor (root-module deps)
app.UseGlobalInterceptors(i ...any)
app.UseGlobalPipes(p ...any)
app.UseGlobalFilters(f ...any)
err = app.Init()                           // compiles routes; Listen/Serve/ServeHTTP call it too
err = app.Listen(":3000")                  // blocks; graceful shutdown on SIGINT/SIGTERM
err = app.Serve(listener)
err = app.Close(ctx)                       // runs shutdown hooks
app.Routes() []nexgo.RouteInfo             // after Init
spec, err := app.OpenAPI()                 // OpenAPI 3.1 JSON
v, err := nexgo.Get[T](app); v := nexgo.MustGet[T](app) // fetch a provider
```

`*nexgo.App` is an `http.Handler`.

Options: `WithLogger(*slog.Logger)`, `WithJSONCodec(c)`, `WithMaxBodySize(n)`,
`WithoutValidation()`, `WithShutdownTimeout(d)`, `WithServer(func(*http.Server))`,
`WithQuietRoutes()`, `WithOpenAPI(OpenAPIOptions{...})`, `Override[T](value)`,
`WithValidationStatus(422)`, `WithStrictBody()`.

## Modules and providers

```go
nexgo.Module(nexgo.ModuleOptions{
	Name        string
	Imports     []*nexgo.ModuleDef
	Providers   []any // constructors func(deps...) T | (T, error), or Value/Provide
	Controllers []any // constructors returning a type with Routes(*nexgo.Router), or such values
	Exports     []any // constructor, nexgo.Token[T](), Provider, or an imported *ModuleDef
	Global      bool  // exports visible everywhere
})
nexgo.Value(&Config{...})                     // ready value under its own type
nexgo.Provide[Iface](ctorOrValue)             // bind to an interface token
nexgo.Token[T]()                              // token for Exports
nexgo.ConfigModule[T](opts...)                // global module providing *T from env; store it in a variable
```

Injectable built-ins: `*slog.Logger`.

Lifecycle hooks (any provider, controller or constructed enhancer):
`OnModuleInit(ctx) error`, `OnApplicationBootstrap(ctx) error`,
`OnModuleDestroy(ctx) error`, `BeforeApplicationShutdown(ctx, signal) error`,
`OnApplicationShutdown(ctx, signal) error`.

## Router (inside `Routes(r *nexgo.Router)`)

```go
r.Prefix("/users")
r.Get/Post/Put/Patch/Delete/Head/Options/All(path, handler, opts...)
r.Handle(method, path, handler, opts...)
r.Group("/admin", func(g *nexgo.Router) { ... }) // inherits everything below
r.Use(...) r.UseGuards(...) r.UseInterceptors(...) r.UsePipes(...) r.UseFilters(...)
r.SetMeta(key, value)
r.Tags("Admin") r.Security("bearer")             // OpenAPI only
```

Paths: `/users/:id`, `/files/*path`. Static beats `:param` beats `*wildcard`.
Trailing slashes are ignored. `%2F` stays inside a param.

## Route options

`HTTPCode(code)`, `Header(name, value)`, `BodyLimit(n)`, `Guards(...)`,
`Interceptors(...)`, `Pipes(...)`, `Filters(...)`, `Middlewares(...)`,
`Meta(key, value)`, `Compose(opts...)`.
OpenAPI: `Summary(s)`, `Description(s)`, `Tags(t...)`, `OperationID(id)`,
`Returns(status, body)`, `Deprecated()`, `Hidden()`, `Security(names...)`.

## Handlers

```go
nexgo.Handle(func(c *nexgo.Ctx, in In) (Out, error))
nexgo.Respond(func(c *nexgo.Ctx) (Out, error))
func(c *nexgo.Ctx) error
```

## Ctx

Request: `c.Request`, `c.Context()`, `c.Method()`, `c.Path()`, `c.Param(name)`,
`c.Query(name)`, `c.QueryValues()`, `c.Header(name)`, `c.Bind(&v)`, `c.RoutePath()`, `c.Meta(key)`.
Response: `c.JSON(status, v)`, `c.Text(status, s)`, `c.Blob(status, ct, b)`,
`c.NoContent(status)`, `c.Redirect(status, url)`, `c.SetHeader(k, v)`,
`c.Response()`, `c.Written()`, `c.StatusCode()`.
Request-scoped values: `c.Set(key, v)`, `c.Get(key)`, `nexgo.Local[T](c, key) (T, bool)`.

## Enhancer interfaces

```go
type Guard interface{ CanActivate(c *nexgo.Ctx) (bool, error) }           // false -> 403
type Interceptor interface{ Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) }
type Pipe interface{ Transform(c *nexgo.Ctx, value any) error }            // value is *DTO
type ExceptionFilter interface{ Catch(c *nexgo.Ctx, err error) error }     // nil = handled
type MiddlewareHandler interface{ Wrap(next nexgo.HandlerFunc) nexgo.HandlerFunc }
type Middleware func(next nexgo.HandlerFunc) nexgo.HandlerFunc
type Validatable interface{ Validate() error }                             // on DTOs
type Responder interface{ Respond(c *nexgo.Ctx, status int) error }        // on results
type OpenAPISecurity interface{ OpenAPISecurity() string }                 // on guards
```

Function forms: `nexgo.GuardFunc`, `nexgo.InterceptorFunc`, `nexgo.PipeFunc`, `nexgo.FilterFunc`.

Order: global middleware, then routing, then controller/group/route
middleware, then guards, then interceptors, then bind and validate,
`Validate()` and pipes, then the handler. Filters run route, group,
controller, global, then the default. Panics are recovered and go through
the filters as `panic: <value>`.

Built-in middleware: `RequestLogger()`, `RequestID()`, `CORS(CORSOptions{...})`,
`FromHTTP(func(http.Handler) http.Handler)`.

## Errors

`NewHTTPError(status, message)`, `BadRequest`, `Unauthorized`, `Forbidden`,
`NotFound`, `Conflict`, `UnprocessableEntity`, `TooManyRequests`,
`InternalServerError`. `.WithCause(err)` keeps the cause for logs and `errors.Is`.
Response body: `{"statusCode":N,"message":string|[]string,"error":"Status Text"}`
(`nexgo.ErrorBody`).

Validation: `*nexgo.ValidationError{Status int; Errors []nexgo.FieldError}`,
`FieldError{Field, Rule, Param, Message}`, `nexgo.NewValidationError(fieldErrs...)`.
`errors.As` finds it as `*ValidationError` or `*HTTPError`.

`nexgo.Optional[T]{Value T; Present, Null bool}` for PATCH bodies, `nexgo.Some(v)`, `o.Get() (T, bool)`.

## Config

```go
cfg, err := nexgo.LoadConfig[T](nexgo.EnvPrefix("APP_"), nexgo.EnvFiles(".env"), nexgo.ConfigLookup(fn))
// tags: env:"NAME" default:"v" validate:"..." envPrefix:"DB_" (on nested structs)
// err is *nexgo.ConfigError{Problems []string}
```

## nexgotest

```go
app := nexgotest.App(t, root, opts...)      // quiet, Init'd, closed at test end
api := nexgotest.New(t, handler)            // Inits a *nexgo.App
api.WithBearer(tok) / api.WithHeader(k, v)  // client copy with a default header
api.Get(p) / Delete / Head / Options        // and Post/Put/Patch(p, body): string|[]byte raw, else JSON
  .Header(k, v).Bearer(tok).Query(k, v)
  .ExpectStatus(n).ExpectHeader(k, v).ExpectJSON(want).ExpectBody(s).ExpectBodyContains(s)
  .Decode(&v) / .Body() / .Status() / .Do()
```
