# Xenon API cheat sheet

Import: `github.com/riteshsaxena/xenon`; tests: `github.com/riteshsaxena/xenon/xenontest`.
Full docs: `go doc -all github.com/riteshsaxena/xenon`.

## Application

```go
app, err := xenon.Create(root *xenon.ModuleDef, opts ...xenon.Option) // builds providers, runs OnModuleInit
app := xenon.New(opts...)                  // no modules or DI; panics on inconsistent options
app.Get/Post/Put/Patch/Delete/Head/Options/All(path, h, opts...) // routes on the app (New or Create)
app.Handle(method, path, h, opts...); app.Group(prefix, func(g *xenon.Router){...})
app.Register(ctrls ...xenon.Controller)    // controller values you built; hooks still run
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
app.Routes() []xenon.RouteInfo             // after Init
spec, err := app.OpenAPI()                 // OpenAPI 3.1 JSON
v, err := xenon.Get[T](app); v := xenon.MustGet[T](app) // fetch a provider
```

`*xenon.App` is an `http.Handler`.

Options: `WithLogger(*slog.Logger)`, `WithJSONCodec(c)`, `WithMaxBodySize(n)`,
`WithoutValidation()`, `WithShutdownTimeout(d)`, `WithServer(func(*http.Server))`,
`WithQuietRoutes()`, `WithOpenAPI(OpenAPIOptions{...})`, `Override[T](value)`,
`WithValidationStatus(422)`, `WithStrictBody()`.

## Modules and providers

```go
xenon.Module(xenon.ModuleOptions{
	Name        string
	Imports     []*xenon.ModuleDef
	Providers   []any // constructors func(deps...) T | (T, error), or Value/Provide
	Controllers []any // constructors returning a type with Routes(*xenon.Router), or such values
	Exports     []any // constructor, xenon.Token[T](), Provider, or an imported *ModuleDef
	Global      bool  // exports visible everywhere
})
xenon.Value(&Config{...})                     // ready value under its own type
xenon.Provide[Iface](ctorOrValue)             // bind to an interface token
xenon.Token[T]()                              // token for Exports
xenon.ConfigModule[T](opts...)                // global module providing *T from env; store it in a variable
```

Injectable built-ins: `*slog.Logger`.

Lifecycle hooks (any provider, controller or constructed enhancer):
`OnModuleInit(ctx) error`, `OnApplicationBootstrap(ctx) error`,
`OnModuleDestroy(ctx) error`, `BeforeApplicationShutdown(ctx, signal) error`,
`OnApplicationShutdown(ctx, signal) error`.

## Router (inside `Routes(r *xenon.Router)`)

```go
r.Prefix("/users")
r.Get/Post/Put/Patch/Delete/Head/Options/All(path, handler, opts...)
r.Handle(method, path, handler, opts...)
r.Group("/admin", func(g *xenon.Router) { ... }) // inherits everything below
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
xenon.Handle(func(c *xenon.Ctx, in In) (Out, error))
xenon.Respond(func(c *xenon.Ctx) (Out, error))
func(c *xenon.Ctx) error
```

## Ctx

Request: `c.Request`, `c.Context()`, `c.Method()`, `c.Path()`, `c.Param(name)`,
`c.Query(name)`, `c.QueryValues()`, `c.Header(name)`, `c.Bind(&v)`, `c.RoutePath()`, `c.Meta(key)`.
Response: `c.JSON(status, v)`, `c.Text(status, s)`, `c.Blob(status, ct, b)`,
`c.NoContent(status)`, `c.Redirect(status, url)`, `c.SetHeader(k, v)`,
`c.Response()`, `c.Written()`, `c.StatusCode()`.
Request-scoped values: `c.Set(key, v)`, `c.Get(key)`, `xenon.Local[T](c, key) (T, bool)`.

## Enhancer interfaces

```go
type Guard interface{ CanActivate(c *xenon.Ctx) (bool, error) }           // false -> 403
type Interceptor interface{ Intercept(c *xenon.Ctx, next xenon.CallHandler) (any, error) }
type Pipe interface{ Transform(c *xenon.Ctx, value any) error }            // value is *DTO
type ExceptionFilter interface{ Catch(c *xenon.Ctx, err error) error }     // nil = handled
type MiddlewareHandler interface{ Wrap(next xenon.HandlerFunc) xenon.HandlerFunc }
type Middleware func(next xenon.HandlerFunc) xenon.HandlerFunc
type Validatable interface{ Validate() error }                             // on DTOs
type Responder interface{ Respond(c *xenon.Ctx, status int) error }        // on results
type OpenAPISecurity interface{ OpenAPISecurity() string }                 // on guards
```

Function forms: `xenon.GuardFunc`, `xenon.InterceptorFunc`, `xenon.PipeFunc`, `xenon.FilterFunc`.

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
(`xenon.ErrorBody`).

Validation: `*xenon.ValidationError{Status int; Errors []xenon.FieldError}`,
`FieldError{Field, In, Rule, Param, Message}` (Rule: a validate rule, or `type`, `json`, `unknown`, `validate`),
`xenon.NewValidationError(fieldErrs...)`. A codec implementing `xenon.StrictDecoder` works with `WithStrictBody`.
`errors.As` finds it as `*ValidationError` or `*HTTPError`.

`xenon.Optional[T]{Value T; Present, Null bool}` for PATCH bodies, `xenon.Some(v)`, `o.Get() (T, bool)`.

## Config

```go
cfg, err := xenon.LoadConfig[T](xenon.EnvPrefix("APP_"), xenon.EnvFiles(".env"), xenon.ConfigLookup(fn))
// tags: env:"NAME" default:"v" validate:"..." envPrefix:"DB_" (on nested structs)
// err is *xenon.ConfigError{Problems []string}
```

## xenontest

```go
app := xenontest.App(t, root, opts...)      // quiet, Init'd, closed at test end
api := xenontest.New(t, handler)            // Inits a *xenon.App
api.WithBearer(tok) / api.WithHeader(k, v)  // client copy with a default header
api.Get(p) / Delete / Head / Options        // and Post/Put/Patch(p, body): string|[]byte raw, else JSON
  .Header(k, v).Bearer(tok).Query(k, v)
  .ExpectStatus(n).ExpectHeader(k, v).ExpectJSON(want).ExpectBody(s).ExpectBodyContains(s)
  .Decode(&v) / .Body() / .Status() / .Do()
```
