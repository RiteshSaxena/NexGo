# Testing

NexGo apps are plain `http.Handler`s with replaceable dependencies, so most
tests need no network, no database and no mocking framework.

## HTTP tests

```go
func newTestApp(t *testing.T, opts ...nexgo.Option) *nexgo.App {
	t.Helper()
	opts = append(opts,
		nexgo.WithLogger(slog.New(slog.DiscardHandler)), // keep test output clean
		nexgo.WithQuietRoutes(),
	)
	app, err := nexgo.Create(AppModule, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Init(); err != nil { // surface route/config errors here
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return app
}

func TestGetUser(t *testing.T) {
	app := newTestApp(t)

	req := httptest.NewRequest("GET", "/users/1", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}
```

If `main` applies global setup (prefix, middleware, filters), put that setup
in a function that both `main` and tests call, so tests exercise the real
configuration:

```go
func NewApp(opts ...nexgo.Option) (*nexgo.App, error) {
	app, err := nexgo.Create(AppModule, opts...)
	if err != nil {
		return nil, err
	}
	app.SetGlobalPrefix("/api")
	app.UseGlobalFilters(DomainErrors)
	return app, nil
}
```

Table-driven tests work well because each request is independent:

```go
cases := []struct {
	name, method, path, body string
	wantStatus               int
	wantBody                 string
}{
	{"found", "GET", "/api/users/1", "", 200, `{"id":1,"name":"Ada"}`},
	{"missing", "GET", "/api/users/99", "", 404, `{"statusCode":404,"message":"user not found","error":"Not Found"}`},
	{"invalid", "POST", "/api/users", `{"name":""}`, 400, `{"statusCode":400,"message":["name should not be empty"],"error":"Bad Request"}`},
}
```

## Fluent assertions with `nexgotest`

The `nexgotest` package removes the request and recorder boilerplate:

```go
import "github.com/riteshsaxena/nexgo/nexgotest"

func TestUsers(t *testing.T) {
	api := nexgotest.New(t, nexgotest.App(t, AppModule))

	api.Get("/users/1").
		ExpectStatus(200).
		ExpectJSON(`{"id":1,"name":"Ada"}`)

	var created User
	api.Post("/users", CreateUserDto{Name: "Grace", Email: "grace@example.com"}).
		Bearer("admin-token").
		ExpectStatus(201).
		ExpectHeader("Location", "/users/2").
		Decode(&created)

	api.Get("/users").Query("limit", "500").
		ExpectStatus(400).
		ExpectBodyContains("limit must not be greater than 100")
}
```

- `nexgotest.App(t, root, opts...)` creates the app with a silent logger, runs `Init`, and closes it when the test ends. Use `nexgotest.New(t, app)` directly when `main` has its own setup function.
- `Post`, `Put` and `Patch` take a body: a string or `[]byte` is sent as is, anything else is encoded as JSON. `Content-Type: application/json` is set unless you set another.
- `ExpectJSON` compares JSON values, ignoring key order and whitespace. Pass a JSON string or any value (a struct, map or slice), which is encoded first.
- Other expectations: `ExpectStatus`, `ExpectHeader`, `ExpectBody` (exact), `ExpectBodyContains`. Read with `Decode(&v)`, `Body()`, `Status()` or `Do()` (the `*httptest.ResponseRecorder`).
- `api.WithBearer(token)` and `api.WithHeader(name, value)` return a client that sends the header on every request.
- Failures are reported with `t.Errorf`, naming the method and path and showing the response body, so one run shows every mismatch.

`nexgotest` works with any `http.Handler`, not only NexGo apps.

## Replacing dependencies

`nexgo.Override[T](value)` swaps the provider registered under token `T` for
`value` before anything is built. The real constructor never runs, and
everything that depends on `T` receives the fake.

```go
type fakeUserRepo struct{}

func (fakeUserRepo) Get(ctx context.Context, id int) (users.User, bool, error) {
	return users.User{ID: id, Name: "Test User"}, true, nil
}

func TestWithFakeRepository(t *testing.T) {
	app := newTestApp(t, nexgo.Override[users.UserRepository](fakeUserRepo{}))
	// requests now hit fakeUserRepo
}
```

- `T` must be the exact token the provider was registered under, such as `UserRepository` for `nexgo.Provide[UserRepository](...)` or `*Config` for `nexgo.Value(&Config{})`. This is why depending on interfaces pays off.
- An override for a token no module registers is an error from `Create`, so a typo or a `T` vs `*T` mix-up can't silently leave the real dependency in place.
- The override value receives lifecycle hooks if it implements them.

To fake only part of a large interface, embed the interface in the fake and
implement just the methods the test uses. Calling any other method panics,
which flags unexpected calls.

```go
type fakeUserRepo struct{ users.UserRepository } // only Get is implemented
```

## Testing a module on its own

Build a small root module around the feature, and supply what its imports
would normally provide:

```go
func TestUsersModule(t *testing.T) {
	testConfig := nexgo.Module(nexgo.ModuleOptions{
		Global:    true,
		Providers: []any{nexgo.Value(&config.Config{AdminToken: "test"})},
		Exports:   []any{nexgo.Token[*config.Config]()},
	})
	root := nexgo.Module(nexgo.ModuleOptions{
		Imports: []*nexgo.ModuleDef{testConfig, users.Module},
	})
	app, err := nexgo.Create(root, nexgo.WithQuietRoutes())
	// ...
}
```

## Testing providers directly

Providers are ordinary Go values. Call their constructors directly, or fetch
fully wired instances from an app:

```go
svc := users.NewUsersService(fakeUserRepo{}, slog.New(slog.DiscardHandler))

// or, with real wiring:
svc := nexgo.MustGet[*users.UsersService](app)
```

## Lifecycle hooks in tests

`Create` runs `OnModuleInit` for providers and controllers, and `Init` runs
it for guards, interceptors, pipes, filters and middleware built from
constructors, then runs `OnApplicationBootstrap`.
`app.Close(ctx)` runs the shutdown hooks. Call it in `t.Cleanup` so
resources opened by providers are released.

## Benchmarks

The same setup works for benchmarks. See `bench_test.go` in the repository
for a writer that avoids `httptest.ResponseRecorder` overhead, so numbers
reflect the framework rather than the recorder.
