# Modules and providers

Modules organize an application into features. Providers are the values
those features are made of: services, repositories, database pools, clients,
configuration. Xenon builds every provider once at startup and injects it
wherever it is needed.

## Declaring a module

```go
var UsersModule = xenon.Module(xenon.ModuleOptions{
	Name:        "UsersModule",
	Imports:     []*xenon.ModuleDef{DatabaseModule},
	Controllers: []any{NewUsersController},
	Providers:   []any{NewUsersService, NewUsersRepository},
	Exports:     []any{NewUsersService},
})
```

| Field | Meaning |
|---|---|
| `Name` | Used in logs and error messages. Defaults to `Module#N`. |
| `Imports` | Modules whose exported providers this module can use. |
| `Providers` | Constructors (or `Provider` values) owned by this module. |
| `Controllers` | Constructors of types that implement `xenon.Controller`. |
| `Exports` | Which providers importing modules can use. |
| `Global` | Makes this module's exports available everywhere, without imports. |

Every application has one root module, passed to `xenon.Create`. A module
imported by several others is still built only once: the same
`*xenon.ModuleDef` always means the same instance.

## Providers are constructors

A provider is a function that returns one value, optionally with an error:

```go
func NewUsersRepository(db *sql.DB) *UsersRepository { ... }
func NewDB(cfg *Config) (*sql.DB, error)            { ... }
```

The return type is the provider's **token**. Any constructor that takes a
`*sql.DB` parameter receives the value `NewDB` returned. Parameters are
matched by exact type, so `*UsersRepository` and `UsersRepository` are
different tokens.

Rules:

- Constructors run once, at `xenon.Create`, in dependency order. Providers are singletons shared by all requests, so make them safe for concurrent use.
- A constructor that returns a non-nil `error` aborts startup, and `Create` returns that error.
- Constructors must not be variadic, and must return `T` or `(T, error)`.
- A module may not register the same token twice.

`*slog.Logger` is always injectable. It is the logger configured with
`xenon.WithLogger`, or `slog.Default()` otherwise.

## Plain values

Use `xenon.Value` when you already have the value:

```go
cfg := &Config{DatabaseURL: os.Getenv("DATABASE_URL")}

xenon.Module(xenon.ModuleOptions{
	Providers: []any{xenon.Value(cfg)}, // token: *Config
})
```

## Binding to an interface

Depend on interfaces and choose the implementation in the module with
`xenon.Provide[T]`:

```go
type UserRepository interface {
	Get(ctx context.Context, id int) (User, error)
}

func NewPostgresUserRepository(db *sql.DB) *postgresUserRepository { ... }
func NewUsersService(repo UserRepository) *UsersService           { ... }

var UsersModule = xenon.Module(xenon.ModuleOptions{
	Providers: []any{
		NewUsersService,
		xenon.Provide[UserRepository](NewPostgresUserRepository),
	},
})
```

`Provide[T]` accepts either a constructor whose result is assignable to `T`
or a value assignable to `T`:

```go
xenon.Provide[Clock](realClock{})
```

Interface tokens are also what makes providers easy to replace in tests
(see [Testing](testing.md)).

## Sharing providers between modules

Providers are private to their module until exported. A module can inject:

1. its own providers,
2. providers exported by modules it imports,
3. providers exported by global modules.

The first match in that order wins, so a module's own provider shadows an
import's. If two imports (or two global modules) export *different*
providers for the same type, `Create` fails naming both modules, rather
than picking one by import order. Import only one, or register one under a
different token. The same provider reached through two paths (such as a
re-export) is fine.

```go
var DatabaseModule = xenon.Module(xenon.ModuleOptions{
	Name:      "DatabaseModule",
	Providers: []any{NewDB},
	Exports:   []any{NewDB}, // other modules may now inject *sql.DB
})

var UsersModule = xenon.Module(xenon.ModuleOptions{
	Name:      "UsersModule",
	Imports:   []*xenon.ModuleDef{DatabaseModule},
	Providers: []any{NewUsersRepository}, // takes *sql.DB
})
```

An `Exports` entry can be:

| Entry | Exports |
|---|---|
| The provider's constructor (`NewDB`) | the constructor's return type |
| `xenon.Token[T]()` | the provider registered for `T` (handy for values and interfaces) |
| A `Provider` from `Value` or `Provide` | its token |
| An imported `*xenon.ModuleDef` | everything that module exports (a re-export) |

A module can also export a provider it imports, which passes it along to its
own importers.

## Global modules

Set `Global: true` for things nearly every module needs, such as
configuration, logging or metrics. Their exports can be injected anywhere
without importing the module. The module still has to be imported once,
usually by the root module.

```go
var ConfigModule = xenon.Module(xenon.ModuleOptions{
	Name:      "ConfigModule",
	Global:    true,
	Providers: []any{xenon.Value(LoadConfig())},
	Exports:   []any{xenon.Token[*Config]()},
})
```

Use global modules sparingly. Explicit imports document what a feature depends on.

## Dynamic modules

A module built from arguments is just a function that returns a
`*xenon.ModuleDef`:

```go
package database

type Options struct {
	URL      string
	MaxConns int
}

func ForRoot(opts Options) *xenon.ModuleDef {
	return xenon.Module(xenon.ModuleOptions{
		Name:      "DatabaseModule",
		Global:    true,
		Providers: []any{xenon.Value(opts), NewPool},
		Exports:   []any{NewPool},
	})
}

func NewPool(opts Options) (*pgxpool.Pool, error) { ... }
```

```go
var AppModule = xenon.Module(xenon.ModuleOptions{
	Imports: []*xenon.ModuleDef{
		database.ForRoot(database.Options{URL: os.Getenv("DATABASE_URL"), MaxConns: 20}),
		users.Module,
	},
})
```

Each call to `ForRoot` creates a new, separate module. Call it once, in the
root module, and import the result wherever it is needed (or make it global).

## Controllers

A controller is a constructor whose result implements `xenon.Controller`:

```go
type Controller interface {
	Routes(r *xenon.Router)
}
```

Controller constructors are injected from their module's scope, like
providers. `Routes` is called once, when the application initializes. See
[Controllers and routing](controllers.md).

## Lifecycle hooks

Any provider or controller can implement these interfaces. Xenon calls each
hook once per instance:

| Interface | When |
|---|---|
| `OnModuleInit(ctx) error` | During `Create`, after every provider is built, in creation order |
| `OnApplicationBootstrap(ctx) error` | During `Init`, after routes are compiled |
| `OnModuleDestroy(ctx) error` | Shutdown, step 1 (reverse creation order) |
| `BeforeApplicationShutdown(ctx, signal) error` | Shutdown, step 2, before the HTTP server stops |
| `OnApplicationShutdown(ctx, signal) error` | Shutdown, step 3, after the server has stopped |

```go
type Database struct{ pool *pgxpool.Pool }

func (d *Database) OnModuleInit(ctx context.Context) error {
	return d.pool.Ping(ctx) // fail startup if the database is unreachable
}

func (d *Database) OnApplicationShutdown(ctx context.Context, signal string) error {
	d.pool.Close()
	return nil
}
```

Because creation order follows dependencies, a provider's dependencies are
initialized before it and destroyed after it. An error from `OnModuleInit` or
`OnApplicationBootstrap` stops startup. Errors from shutdown hooks are
collected and returned by `Close` (or `Listen`). `signal` is the OS signal's
name (such as `"interrupt"`), or `""` when you call `app.Close` yourself.

## Getting providers from the app

Outside the dependency graph, for example in `main` or in a test, fetch a
provider by type:

```go
svc, err := xenon.Get[*users.UsersService](app)
repo := xenon.MustGet[users.UserRepository](app) // panics if missing
```

## Startup errors

Dependency problems are reported by `xenon.Create`, before any request is served.

**Missing dependency.** `?` marks the argument that can't be found:

```text
Xenon can't resolve dependencies of *users.UsersService (?, *slog.Logger). Please make sure that the argument users.UserRepository at index [0] is available in the UsersModule context.
Potential solutions:
  - If users.UserRepository is a provider, is it part of UsersModule's Providers?
  - If users.UserRepository comes from another module, does that module export it, and does UsersModule import that module?
```

**Circular dependency.** The chain is printed:
`xenon: circular dependency detected: *a.A -> *b.B -> *a.A`. Break the cycle
by extracting the shared part into a third provider, or by passing a narrower
interface.

**Nil import.** `UsersModule imports a nil module at index [0]` usually
means two package-level module variables refer to each other, so one of them
was used before Go initialized it. Restructure so the dependency only goes
one way.
