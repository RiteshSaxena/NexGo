# Changelog

## Unreleased

## v0.4.0 (2026-12-11)

### Breaking changes

- Values of the wrong type are validation errors. A body value of the wrong
  JSON type (`{"title": 5}`) names its field (`title must be a string`) and
  a param, query or header that can't be converted keeps its message
  (`id must be a valid int`), both with rule `type`. Malformed JSON is one
  with rule `json` (`invalid JSON body`). They use the validation status
  (`WithValidationStatus`), and their `message` is now a list, like other
  validation errors: `{"message":["id must be a valid int"]}` instead of
  `{"message":"id must be a valid int"}`. `Ctx.Bind` with no body is a
  validation error with rule `required`. To update: clients that read
  `message` as a string for these errors must accept a list; tests that
  assert the old bodies need the list form; with `WithValidationStatus`
  set, expect that status instead of 400 for these errors.

### Added

- `FieldError.In` says where the value came from: `path`, `query`,
  `header` or `body`. A filter can, for example, answer a malformed path ID
  with 404.
- `StrictDecoder`: a custom codec with a `DecodeStrict` method can be used
  with `WithStrictBody`.
- `ValidationError.Unwrap` returns the decoder's or converter's error.

### Changed

- The missing-dependency error starts with `xenon:` like every other Xenon
  error: `xenon: can't resolve dependencies of *users.UsersService (?, *slog.Logger): the argument users.UserRepository at index [0] is not available in UsersModule.`

## v0.3.0 (2026-12-11)

### Breaking changes

- The framework is renamed from NexGo to Xenon. The module path is now
  `github.com/riteshsaxena/xenon` (was `github.com/riteshsaxena/nexgo`),
  the package `xenon`, and the test helpers `xenontest` (was `nexgotest`).
  Error messages start with `xenon:`. The API is otherwise unchanged:
  replace the imports and the `nexgo.`/`nexgotest.` qualifiers, then run
  `go mod tidy`. The old module path's final release, v0.2.1, only marks
  it deprecated, so `go get` and `go list -m -u` point to the new one.

### Added

- `ValidationError` and `FieldError`: validation failures carry the field
  path, rule, parameter and message of each failure. An exception filter
  can find them with `errors.As` and send any format. The default response
  body is unchanged, and `errors.As` still finds an `*HTTPError`.
- `WithValidationStatus(code)` sets the status of validation failures (such
  as 422). It also applies to plain errors from `Validate()` methods, which
  now become a `ValidationError` with Rule `validate`.
- `Optional[T]` for JSON body fields tells a key that was left out from one
  sent as `null`, for partial updates. Validation rules apply to the value
  when one was sent, nested structs are validated, and OpenAPI documents it
  as nullable.
- `WithStrictBody()` rejects body keys that match no field, as a
  `ValidationError` naming the key (rule `unknown`).
- A `message` tag replaces the messages of a field's rules, in input
  structs and config.
- `New(opts...)` creates an app without modules or dependency injection.
  Routes can be added on the app itself (`app.Get`, `app.Post`, ...,
  `app.Handle`, `app.Group`), with `New` or `Create`, and `app.Register`
  mounts controllers built by hand, with their lifecycle hooks.
  `ModuleOptions.Controllers` also accepts controller values.
- A `datetime=layout` validation rule for strings, documented in OpenAPI as
  `date`, `date-time` or `time` for the standard layouts.

## v0.2.0 (2026-12-05)

### Breaking changes

- `CORS` panics when `AllowCredentials` is set without an explicit `Origins`
  list. Previously it reflected any request origin with credentials allowed,
  which let any site make credentialed requests.
- `SetGlobalPrefix`, `Use` and the `UseGlobal...` methods panic when called
  after `Init` (or `Listen`, `Serve`, or the first request). Previously such
  calls were silently ignored.
- `Use`, `Router.Use` and `Middlewares` take `...any`. Passing a
  `[]Middleware` with `...` no longer compiles; pass the values directly or
  convert the slice.
- Misconfigured inputs are startup errors instead of silent request-time
  failures: a `default` that doesn't convert to the field's type or breaks
  the field's own `validate` rules, an embedded pointer to a struct with
  source tags, a `param` tag naming no parameter of the route path, and
  `param`/`query`/`header` tags inside a non-embedded nested struct. Config
  fields with an invalid `default`, or one that breaks their rules, make
  `LoadConfig` return an error naming the field. Each error names the field
  and how to fix it.
- `Serve` and `Listen` after `Close` return `http.ErrServerClosed` instead
  of serving an app whose shutdown hooks have already run.
- More misconfigurations fail at startup instead of being ignored: a
  `param`, `query`, `header`, `validate` or `env` tag on an unexported
  field; a config section held by pointer, slice, array or map
  (`DB *DBConfig`, `Servers []Section`) or in an unexported field; and two
  imports (or two global modules) exporting different providers for the
  same type, which used to resolve silently by import order. Calling
  `xenon.ConfigModule` inline in two modules hits the last one: create it
  once and store it in a variable.
- `Close(ctx)` returns when `ctx` is done even if a lifecycle hook is still
  running, with an error wrapping `ctx.Err()`. The first call's `ctx`
  bounds the shutdown and closes the server when it ends; a later call's
  only bounds its own wait.
- A panic in a shutdown hook is returned as an error from `Close` (and
  `Listen`/`Serve`) instead of propagating, and the remaining hooks still
  run.

### Added

- **OpenAPI 3.1 generation.** `WithOpenAPI` serves `/openapi.json` and an
  interactive `/docs` page; `app.OpenAPI()` returns the document. Paths,
  parameters, request bodies, response schemas, status codes and validation
  constraints come from typed handlers, with no annotations. Optional route
  options: `Summary`, `Description`, `Tags`, `OperationID`, `Returns`,
  `Deprecated`, `Hidden`, `Security`. Guards implementing
  `OpenAPISecurity` document their scheme on every route they protect.
- **Typed configuration.** `LoadConfig[T]` and `ConfigModule[T]` read a
  struct from environment variables and `.env` files using `env`,
  `default`, `validate` and `envPrefix` tags, reporting every problem at
  once. Options: `EnvPrefix`, `EnvFiles`, `ConfigLookup`.
- **`xenontest` package** with fluent HTTP assertions:
  `api.Get("/users/1").ExpectStatus(200).ExpectJSON(...)`.
- **Middleware with injected dependencies.** `Use`, `Router.Use` and
  `Middlewares` accept constructors returning a `Middleware` or a
  `MiddlewareHandler` (a type with a `Wrap` method), like guards do.
- `time.Duration` fields in param, query and header binding.
- MIT license.
- `AGENTS.md` for contributors, and an Agent Skill for building Xenon apps
  (`skills/xenon-app`).
- `BodyLimit(n)` route option to override `WithMaxBodySize` per route.
- Optional inputs: pointer fields (`*int`, `*time.Time`) tagged `param`,
  `query` or `header` stay `nil` when the value is missing.
- Query slices of any scalar or `TextUnmarshaler` type (`[]int`,
  `[]uuid.UUID`), not only `[]string`.
- Validation recurses into slices of struct pointers (`[]*Item`).
- Automatic `204` replies to `OPTIONS` with an `Allow` header. `Allow` now
  lists `HEAD` wherever `GET` is allowed, and `OPTIONS`.
- Encoded slashes (`%2F`) stay inside a path segment, and param values are
  unescaped.
- Fuzz tests for the router, the binder, query parsing and `.env` values, and a CI workflow.
- Validation rules on pointer fields (`Limit *int` with
  `validate:"omitempty,min=1"`, `Email *string` with `validate:"email"`)
  apply to the pointed-to value; `nil` passes. They used to be a startup
  error.

### Changed

- `Override[T]` makes `Create` fail when no module registers `T`, instead
  of silently doing nothing.
- `FromHTTP` turns errors into responses inside the wrapped handler, so
  net/http middleware (such as `http.TimeoutHandler`) sees and sends the
  real error response. Middleware outside the `FromHTTP` layer sees the
  matched route, params, status and size, but no longer the error value.
- The OpenAPI spec and docs routes run through global guards,
  interceptors and filters like every other route.
- The docs page loads Swagger UI 5.36.0 with Subresource Integrity instead
  of the floating `@5` tag.
- `default` on a slice `query` field is a comma-separated list
  (`default:"a,b"`); it used to be ignored.

### Fixed

- Guards, interceptors, pipes and filters given as constructors are built
  once per declaration. Two closures from the same factory
  (`RoleGuard("admin")`, `RoleGuard("user")`) no longer share one instance.
- Global enhancers given as constructors are resolved once, in the root
  module, instead of once per controller module.
- Constructor-built enhancers receive `OnModuleInit`.
- A JSON body can no longer set fields tagged `param`, `query` or `header`,
  even when that source is absent from the request.
- `FromHTTP` no longer lets a handler that outlives its middleware (for
  example under `http.TimeoutHandler`) use a pooled `Ctx` belonging to a
  later request.
- Panics now reach route, group and controller filters, not only global
  ones. Panics in global middleware are recovered.
- `Serve`/`Listen` return only after shutdown hooks have finished, also when
  `Close` is called from elsewhere or the server fails.
- A failed `Create` runs shutdown hooks on the providers it already built.
- The body size limit applies to every route, including handlers that read
  `c.Request.Body` directly. Returning the resulting `*http.MaxBytesError`
  produces a `413`.
- The response writer exposes `http.Hijacker` and `io.ReaderFrom` when the
  server's writer does.
- Error responses are no longer dropped when the message contains invalid
  UTF-8 (such as a 404 for a malformed path). Invalid bytes are replaced
  with U+FFFD, and a failing custom codec falls back to a plain JSON error.
- Errors behind `FromHTTP(http.TimeoutHandler)` (404, 405 and handler
  errors) were sent as an empty `200`.
- `Flush` and `Hijack` failed behind any `FromHTTP` middleware, breaking
  server-sent events and WebSockets.
- `Serve` hung when the `*http.Server` (from `WithServer`) was closed
  directly; it now runs the shutdown hooks and returns.
- `app.OpenAPI()` deadlocked when called from an `OnApplicationBootstrap`
  hook.
- OpenAPI: `/items:batch` was documented with a path parameter; a `*`
  wildcard bound with `param:"*"` produced two parameters; named string
  results (`type Status string`) were documented as `text/plain` though
  they are sent as JSON.
- `.env` files: `KEY=value # comment` kept the comment in the value.

- Embedded structs of unexported types were skipped by the binder,
  validator, config loader and OpenAPI parameters: their `query`/`header`
  fields stayed zero, their `validate` rules never ran (though the body was
  decoded into them and the spec documented the rules), and their config
  fields were never loaded.
- `.env` files: `KEY= # comment` loaded the comment as the value.
- A `*string` result was documented as `text/plain` though it is sent as
  JSON.
- Middleware outside `FromHTTP` saw status `0` after a hijack; it now sees
  `101`, as without `FromHTTP`.
- A shutdown hook that ignored its context hung `Listen`/`Serve` forever,
  and further signals were swallowed. Shutdown is now bounded by
  `WithShutdownTimeout`, and a second Ctrl-C ends the process.
- `Content-Type` was matched case-sensitively, so `Application/JSON` got a
  `415`.
- After a timed-out shutdown the server kept serving if the stuck step came
  before stopping it. The server is now closed when shutdown gives up.
- `Close` with an already-done context sometimes reported a timeout after a
  shutdown that had finished cleanly, and a timeout caused by in-flight
  requests was blamed on lifecycle hooks. Timeout errors now name the step
  still running.
- The error for `xenon.ConfigModule` called inline in two modules now says
  to create it once and store it in a variable.

### Performance

- Map-indexed lookup for routing levels with many static siblings.
- Query values are scanned in place instead of being parsed into a map.
  Query binding with a slice field went from 9 allocations to 4.
- The JSON `Content-Type` and static route headers are prepared once.
  Typed JSON routes save one allocation per request.
- Responses over 2 KiB carry a `Content-Length`.
- Validating nested structs and slices of them no longer allocates for
  valid input (it allocated once per nested struct and slice element).
- A `header` tag that isn't in canonical form (`header:"x-request-id"`) no
  longer costs an allocation per request.

## v0.1.0

First release.
