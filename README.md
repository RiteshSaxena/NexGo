# Xenon

**A modular, high-performance web framework for Go.**

*Xenon was called NexGo (`github.com/riteshsaxena/nexgo`) up to v0.2.0.
See the [changelog](CHANGELOG.md) for moving over.*

Xenon gives large Go services a clear structure (modules, dependency
injection, controllers, guards, interceptors, validated request DTOs)
without making requests pay for it. All wiring and reflection happens once
at startup. Each request runs through precompiled code, a zero-allocation
router and pooled contexts.

```go
type CreateUserDto struct {
	Name  string `json:"name"  validate:"required,min=2"`
	Email string `json:"email" validate:"required,email"`
}

func (c *UsersController) Routes(r *xenon.Router) {
	r.Prefix("/users")
	r.Get("/:id", xenon.Handle(c.findOne))
	r.Post("/", xenon.Handle(c.create), xenon.Guards(NewAuthGuard))
}

func (c *UsersController) create(ctx *xenon.Ctx, dto CreateUserDto) (User, error) {
	return c.users.Create(ctx.Context(), dto) // dto is already bound and validated
}
```

## Features

- **Modules and dependency injection.** Group code by feature, register constructors, and let Xenon wire them. Missing or circular dependencies are reported at startup with an explanation, not at request time.
- **Typed handlers.** Declare a struct, tag where each field comes from (path, query, header or JSON body), and receive it already converted and validated.
- **Built-in validation.** `validate:"required,min=2,email"` tags, nested structs, and readable error messages returned all at once.
- **OpenAPI from your code.** A complete OpenAPI 3.1 document and interactive docs page, generated from routes, input structs, validation rules and result types. No annotations, and no cost per request.
- **A full request pipeline.** Middleware, guards, interceptors, pipes and exception filters, applied globally, per controller, per group or per route. Any of them can have dependencies injected.
- **Typed configuration.** Load a struct from environment variables and `.env` files with `env`, `default` and `validate` tags; every problem is reported at startup.
- **Lifecycle hooks and graceful shutdown** for opening and closing databases, queues and workers.
- **Testable by design.** Swap any dependency for a fake with one option, and assert on responses fluently with `xenontest`, with no network.
- **Plain `net/http`.** HTTP/2, TLS and the whole ecosystem of standard middleware keep working.

## Install

Requires Go 1.27 or newer.

```bash
go get github.com/riteshsaxena/xenon
```

## Hello, Xenon

```go
package main

import (
	"log"

	"github.com/riteshsaxena/xenon"
)

type Greeting struct {
	Message string `json:"message"`
}

// A provider: any constructor function.
type GreetService struct{}

func NewGreetService() *GreetService { return &GreetService{} }

func (s *GreetService) Greet(name string) Greeting {
	return Greeting{Message: "Hello, " + name + "!"}
}

// A controller: its dependencies are injected through the constructor.
type GreetController struct{ svc *GreetService }

func NewGreetController(svc *GreetService) *GreetController {
	return &GreetController{svc: svc}
}

type GreetParams struct {
	Name string `param:"name" validate:"min=2,max=32"`
}

func (c *GreetController) Routes(r *xenon.Router) {
	r.Prefix("/greet")
	r.Get("/:name", xenon.Handle(c.greet))
}

func (c *GreetController) greet(ctx *xenon.Ctx, in GreetParams) (Greeting, error) {
	return c.svc.Greet(in.Name), nil
}

var AppModule = xenon.Module(xenon.ModuleOptions{
	Name:        "AppModule",
	Controllers: []any{NewGreetController},
	Providers:   []any{NewGreetService},
})

func main() {
	app, err := xenon.Create(AppModule)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(app.Listen(":3000"))
}
```

```console
$ curl localhost:3000/greet/Ada
{"message":"Hello, Ada!"}

$ curl localhost:3000/greet/A
{"statusCode":400,"message":["name must be longer than or equal to 2 characters"],"error":"Bad Request"}
```

Modules are optional. The same endpoint without them:

```go
func main() {
	app := xenon.New()
	app.Get("/greet/:name", xenon.Handle(func(c *xenon.Ctx, in GreetParams) (Greeting, error) {
		return Greeting{Message: "Hello, " + in.Name + "!"}, nil
	}))
	log.Fatal(app.Listen(":3000"))
}
```

See [Without modules](docs/application.md#without-modules).

## Performance

These benchmarks run the full Xenon pipeline (routing, injected controller,
binding, validation, exception handling, JSON) against a bare
`net/http.ServeMux` handler doing the same work. Measured with Go 1.27 on
Apple Silicon (`go test -bench . -benchmem`):

| Benchmark | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| Xenon static route | 82 | 0 | 0 |
| `net/http` ServeMux static route | 139 | 20 | 2 |
| Xenon `:id` param → typed input → JSON | 332 | 56 | 3 |
| `net/http` ServeMux `{id}` → JSON | 358 | 56 | 3 |
| Xenon JSON body → bind → validate → JSON | 700 | 184 | 6 |
| Xenon query + header binding (`*int`, `[]string`) → JSON | 593 | 128 | 4 |
| Router lookup (4 segments, 2 params) | 52 | 0 | 0 |
| Router lookup, 300 sibling routes | 34 | 0 | 0 |

[docs/performance.md](docs/performance.md) explains where the speed comes from and how to keep it.

## Documentation

| Guide | What it covers |
|---|---|
| [Getting started](docs/getting-started.md) | Install, a first app, project layout |
| [Modules and providers](docs/modules.md) | Dependency injection, exports, global and dynamic modules, interfaces |
| [Controllers and routing](docs/controllers.md) | Routes, path patterns, groups, handler types, responses |
| [Request input and validation](docs/validation.md) | Binding tags, validation rules, error format |
| [Request pipeline](docs/pipeline.md) | Middleware, guards, interceptors, pipes, metadata, execution order |
| [Error handling](docs/errors.md) | `HTTPError`, exception filters, panics |
| [The application](docs/application.md) | Options, global setup, listening, lifecycle hooks, shutdown |
| [Configuration](docs/configuration.md) | Typed config from environment variables and `.env` files |
| [OpenAPI and API docs](docs/openapi.md) | Generated OpenAPI 3.1 document and docs page |
| [Testing](docs/testing.md) | Fluent HTTP assertions, overriding providers |
| [Performance](docs/performance.md) | Benchmarks, design, guidelines |

A complete example app lives in [examples/basic](examples/basic). It has
typed configuration, an auth guard with injected dependencies, role-based
access via route metadata, validation, generated API docs and tests.

```bash
go run ./examples/basic   # then open http://localhost:3000/docs
```

## Working with AI coding agents

Xenon ships an [Agent Skill](skills/xenon-app/SKILL.md) that teaches coding
agents (Claude Code and other tools that read `SKILL.md`) how to build Xenon
apps: project layout, DTOs and validation, guards, config, OpenAPI, tests,
and the rules that prevent common mistakes. Copy it into your project from
the module you already depend on, so it matches your Xenon version:

```bash
mkdir -p .claude/skills
cp -R "$(go list -m -f '{{.Dir}}' github.com/riteshsaxena/xenon)/skills/xenon-app" .claude/skills/
chmod -R u+w .claude/skills/xenon-app
```

Agents working on Xenon itself should read [AGENTS.md](AGENTS.md).

## License

[MIT](LICENSE)
