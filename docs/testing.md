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
- An override for a token nobody registered has no effect.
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

`Create` runs `OnModuleInit` and `Init` runs `OnApplicationBootstrap`.
`app.Close(ctx)` runs the shutdown hooks. Call it in `t.Cleanup` so
resources opened by providers are released.

## Benchmarks

The same setup works for benchmarks. See `bench_test.go` in the repository
for a writer that avoids `httptest.ResponseRecorder` overhead, so numbers
reflect the framework rather than the recorder.
