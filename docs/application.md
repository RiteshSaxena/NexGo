# The application

`xenon.Create` turns a root module into a running application. To use
Xenon without modules and dependency injection, see
[Without modules](#without-modules).

```go
func main() {
	app, err := xenon.Create(AppModule,
		xenon.WithLogger(slog.New(slog.NewJSONHandler(os.Stdout, nil))),
		xenon.WithShutdownTimeout(30*time.Second),
	)
	if err != nil {
		log.Fatal(err)
	}

	app.SetGlobalPrefix("/api/v1")
	app.Use(xenon.RequestID(), xenon.RequestLogger())
	app.UseGlobalFilters(DomainErrors)

	if err := app.Listen(":3000"); err != nil {
		log.Fatal(err)
	}
}
```

## Without modules

Modules and dependency injection are optional. `xenon.New` returns an app
with none, where you add routes directly and register controllers you have
built yourself:

```go
func main() {
	db := OpenDB()
	auth := NewAuthGuard(NewTokenService())

	app := xenon.New(xenon.WithValidationStatus(http.StatusUnprocessableEntity))
	app.Use(xenon.RequestLogger())
	app.Get("/health", func(c *xenon.Ctx) error { return c.Text(200, "ok") })
	app.Group("/admin", func(g *xenon.Router) {
		g.UseGuards(auth)
		g.Get("/stats", xenon.Respond(stats))
	})
	app.Register(NewOrdersController(db)) // any type with Routes(*xenon.Router)

	log.Fatal(app.Listen(":3000"))
}
```

- **Routes on the app:** `Get`, `Post`, `Put`, `Patch`, `Delete`, `Head`, `Options`, `All`, `Handle` and `Group` work like the `Router` methods inside a controller, and with `Create` as well. Like the other setup methods, they panic after `Init`.
- **`Register`** mounts controller values. Their lifecycle hooks (`OnModuleInit`, `OnApplicationShutdown` and the rest) run as for injected controllers. `ModuleOptions.Controllers` also accepts controller values next to constructors.
- **Enhancers** are passed as values. A constructor with parameters fails at `Init`, since there are no providers to inject.
- **Everything else is the same:** typed handlers, validation, guards, interceptors, pipes, filters, OpenAPI, `xenontest`.
- **Errors:** `New` panics if its options are inconsistent, where `Create` would return the error.

You can start with `New` and move to modules as the app grows: the
controllers, handlers and enhancers don't change.

## Startup phases

1. **`Create`** builds the dependency graph, constructs every provider and controller, and runs `OnModuleInit` hooks. Dependency errors are returned here. If `Create` fails, the providers it already built get their shutdown hooks, so connections opened so far are closed.
2. **Global setup.** Call `SetGlobalPrefix`, `Use` and the `UseGlobal...` methods.
3. **`Init`** calls each controller's `Routes`, compiles every route, builds guards, interceptors, pipes and filters given as constructors (running their `OnModuleInit`), and runs `OnApplicationBootstrap` hooks. Route conflicts, unsupported handler types and invalid validation tags are reported here.
4. **Serving.**

`Listen`, `Serve` and the first `ServeHTTP` call run `Init` automatically.
Call `app.Init()` yourself to catch configuration errors before serving.
`Init` runs once, so global setup must happen before it. Calling
`SetGlobalPrefix`, `Use` or a `UseGlobal...` method after `Init` has started
panics, so a misplaced call fails loudly instead of being ignored.

## Options

| Option | Default | |
|---|---|---|
| `xenon.WithLogger(*slog.Logger)` | `slog.Default()` | Framework logs. Also the injectable `*slog.Logger`. |
| `xenon.WithJSONCodec(codec)` | `encoding/json/v2` | JSON encoder and decoder for bodies and responses. |
| `xenon.WithMaxBodySize(n)` | 4 MiB | Maximum request body size for every route, whether the body is bound or read directly from `c.Request.Body`. `0` or less disables the limit. Override per route with `xenon.BodyLimit(n)`. |
| `xenon.WithoutValidation()` | validation on | Disables `validate` tags. |
| `xenon.WithValidationStatus(code)` | 400 | Status of validation failures, such as `422` (see [Validation errors](validation.md#the-status-code)). |
| `xenon.WithStrictBody()` | off | Rejects JSON body keys that match no field, as a validation error. Needs the built-in codec, or a custom one implementing `xenon.StrictDecoder`. |
| `xenon.WithShutdownTimeout(d)` | 10s | How long graceful shutdown may take. |
| `xenon.WithServer(func(*http.Server))` | | Adjust the server `Listen` creates (timeouts, limits). |
| `xenon.WithQuietRoutes()` | routes logged | Skips the "Mapped route" log lines. |
| `xenon.WithOpenAPI(xenon.OpenAPIOptions{...})` | off | Serves a generated OpenAPI 3.1 document and docs page (see [OpenAPI](openapi.md)). |
| `xenon.Override[T](value)` | | Replaces a provider (see [Testing](testing.md)). `Create` fails if no module registers `T`. |

### Custom JSON codec

```go
type JSONCodec interface {
	Encode(w io.Writer, v any) error
	Decode(r io.Reader, v any) error
}
```

```go
type sonicCodec struct{}

func (sonicCodec) Encode(w io.Writer, v any) error { return sonic.ConfigDefault.NewEncoder(w).Encode(v) }
func (sonicCodec) Decode(r io.Reader, v any) error { return sonic.ConfigDefault.NewDecoder(r).Decode(v) }

app, _ := xenon.Create(AppModule, xenon.WithJSONCodec(sonicCodec{}))
```

#### Formatting every timestamp the same way

`time.Time` encodes as RFC 3339 with as many fractional digits as it
needs (`…11.44Z`). If clients expect a fixed format, such as exactly three
digits (`…11.440Z`), set it once in a codec rather than wrapping every
field in your own type. It applies to `time.Time` and `*time.Time`
anywhere in a response:

```go
type appJSON struct{}

var encodeTimes = json.JoinOptions(
	jsontext.AllowInvalidUTF8(true),
	json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, t time.Time) error {
		return enc.WriteToken(jsontext.String(t.UTC().Format("2006-01-02T15:04:05.000Z07:00")))
	})),
)

func (appJSON) Encode(w io.Writer, v any) error { return json.MarshalWrite(w, v, encodeTimes) }
func (appJSON) Decode(r io.Reader, v any) error { return json.UnmarshalRead(r, v) }

// Only needed with xenon.WithStrictBody.
func (appJSON) DecodeStrict(r io.Reader, v any) error {
	return json.UnmarshalRead(r, v, json.RejectUnknownMembers(true))
}

app, _ := xenon.Create(AppModule, xenon.WithJSONCodec(appJSON{}), xenon.WithStrictBody())
```

This costs a little on every response (about 35 ns, plus an allocation per
timestamp), so only do it if clients need it. Decoding is unchanged, so any
RFC 3339 time is accepted.

`WithStrictBody` works with a custom codec only if it has a `DecodeStrict`
method (`xenon.StrictDecoder`), as above; otherwise `Create` fails.

## Global setup

| Method | |
|---|---|
| `SetGlobalPrefix(prefix)` | Prefixes every route, such as `/api/v1`. |
| `Use(middleware...)` | Global middleware. Runs for every request, including 404s. Accepts constructors, like guards. |
| `UseGlobalGuards(...)` | Guards for every route. |
| `UseGlobalInterceptors(...)` | Interceptors for every route. |
| `UseGlobalPipes(...)` | Pipes for every typed route. |
| `UseGlobalFilters(...)` | Exception filters for every route, and for 404s, 405s and panics. |

Global guards, interceptors, pipes and filters can be constructors. Their
dependencies are resolved from the root module. See
[Request pipeline](pipeline.md).

## Serving

### `Listen` and `Serve`

```go
app.Listen(":3000")        // listen on an address
app.Serve(listener)        // or use a listener you created
```

Both block until the process receives `SIGINT` or `SIGTERM`, `app.Close` is
called, or the server fails. In every case they shut down gracefully, run
the shutdown hooks, and only then return: `nil` on a clean shutdown,
otherwise the server error joined with any errors from the hooks.

Shutdown after a signal is bounded by `WithShutdownTimeout`. If a hook
ignores its context, or requests are still running, when the timeout ends,
`Listen` closes the server anyway and returns an error wrapping
`context.DeadlineExceeded` that names the step it was waiting for, instead
of hanging.
After the first signal Xenon stops listening for more, so a second Ctrl-C
ends the process at once.

The server has `ReadHeaderTimeout` of 10s and `IdleTimeout` of 120s. Change
these, or set any other `http.Server` field, with `WithServer`:

```go
xenon.WithServer(func(s *http.Server) {
	s.ReadTimeout = 15 * time.Second
	s.WriteTimeout = 30 * time.Second
	s.MaxHeaderBytes = 1 << 20
})
```

### Bring your own server

`*xenon.App` is an `http.Handler`, so it works with any server, router or
serverless adapter. This is also how to serve TLS with HTTP/2:

```go
if err := app.Init(); err != nil {
	log.Fatal(err)
}
srv := &http.Server{Addr: ":443", Handler: app}
go func() {
	if err := srv.ListenAndServeTLS("cert.pem", "key.pem"); err != http.ErrServerClosed {
		log.Fatal(err)
	}
}()

stop := make(chan os.Signal, 1)
signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
<-stop

ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
defer cancel()
srv.Shutdown(ctx)
app.Close(ctx) // runs the shutdown hooks
```

A closed app stays closed: `Serve` and `Listen` after `Close` return
`http.ErrServerClosed` without serving.

Mount Xenon next to other handlers:

```go
mux := http.NewServeMux()
mux.Handle("/legacy/", legacyHandler)
mux.Handle("/", app)
```

## Lifecycle and shutdown

On shutdown, whether from `Listen` receiving a signal or from
`app.Close(ctx)`, Xenon runs, in order:

1. `OnModuleDestroy` on every provider and controller, in reverse creation order.
2. `BeforeApplicationShutdown`, in reverse creation order.
3. Stops the HTTP server, waiting for in-flight requests until the shutdown timeout.
4. `OnApplicationShutdown`, in reverse creation order.

Shutdown runs at most once. Errors from every step are joined and returned.
Concurrent calls to `Close` wait for the first one to finish and return the
same result. Each call also returns when its own `ctx` is done (after a
short grace for steps that respect it), with an error wrapping `ctx.Err()`
that names the step still running. Remaining hooks keep running in the
background. Once shutdown has finished, `Close` returns its result whatever
state `ctx` is in.

The first call's `ctx` bounds the shutdown itself: the hooks receive it,
and when it ends the server is closed, cutting off requests still running.
A later call's `ctx` only bounds how long that call waits, so a short
timeout there can't cut short a graceful shutdown already under way.

A hook that panics doesn't stop the shutdown: the panic becomes an error
(`xenon: *db.Pool.OnModuleDestroy panicked: ...`) joined into the result,
and the remaining steps still run.
The hooks are described in
[Modules and providers](modules.md#lifecycle-hooks).

## Logging

Xenon logs through `log/slog`:

- one "Mapped route" line per route at startup (turn off with `WithQuietRoutes`),
- a startup line with the listening address,
- unhandled errors, 5xx errors and recovered panics,
- one line per request if you add `xenon.RequestLogger()`.

Inject `*slog.Logger` into your own providers to use the same logger.

## Introspection

```go
for _, r := range app.Routes() { // after Init
	fmt.Println(r.Method, r.Path, r.Controller)
}

users := xenon.MustGet[*users.UsersService](app)
```
