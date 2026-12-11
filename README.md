# Xenon

**A modular, high-performance web framework for Go.**

Write each endpoint as an ordinary Go function that takes a typed input and
returns a result. Xenon binds the input from the path, query, headers and
body, validates it, turns errors into consistent responses, and documents
the whole API as OpenAPI. Grow into modules with dependency injection when
the service gets large, or skip them while it's small.

All the work that inspects your types happens once, at startup, and any
mistake is reported there along with how to fix it. Requests then run on
precompiled code and a zero-allocation router, matching or beating
hand-written `net/http` handlers in the [benchmarks](#performance).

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
- **Built for AI coding agents.** Xenon ships a skill that teaches agents to build Xenon apps, and its design gives agents fast, exact feedback: one handler shape, mistakes reported at startup with the fix, structured validation errors, and in-process tests. See [below](#built-for-ai-coding-agents).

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

## Built for AI coding agents

Agents write better code when the framework tells them, quickly and
precisely, what they got wrong. Xenon is designed around that.

**A skill that ships with the module.** [`skills/xenon-app`](skills/xenon-app/SKILL.md)
teaches coding agents (Claude Code and other tools that read `SKILL.md`)
how to build Xenon apps: project layout, DTOs and validation, guards,
config, OpenAPI, tests, and the rules that prevent common mistakes. It has
a compact API reference and copy-ready recipes. Copy it from the module you
already depend on, so it always matches your Xenon version:

```bash
mkdir -p .claude/skills
cp -R "$(go list -m -f '{{.Dir}}' github.com/riteshsaxena/xenon)/skills/xenon-app" .claude/skills/
chmod -R u+w .claude/skills/xenon-app
```

**Mistakes fail at startup, with the fix.** Wiring, routing and validation
are checked when the app starts, so an agent finds out by running the tests
once, not from a bug report later. Every error names what is wrong and
where:

```text
xenon: can't resolve dependencies of *orders.OrdersRepo (?): the argument *db.DB at index [0] is not available in OrdersModule.
Potential solutions:
  - If *db.DB is a provider, is it part of OrdersModule's Providers?
  - If *db.DB comes from another module, does that module export it, and does OrdersModule import that module?
```

```text
xenon: *orders.OrdersController GET /orders/:id: input field struct { ID int "param:\"orderId\"" }.ID has param:"orderId" but the path has no :orderId (it has :id)
```

A misspelled validation rule, a tag on an unexported field, a default that
breaks its own rule, or two modules exporting the same type: none of these
is ignored silently.

**One way to write an endpoint.** A handler is a function from a typed
input to a typed result: `func(c *xenon.Ctx, in CreateOrderDto) (Order, error)`.
The input's tags say where each value comes from and how it is validated.
There is no binding or validation code to forget, and the same types produce
the OpenAPI document.

**Errors a program can read.** Validation failures carry the field path,
rule, source and message (`{Field: "items.0.qty", In: "body", Rule: "min",
Param: "1"}`), so an agent can check a response exactly instead of
matching strings.

**Tests without a server.** [`xenontest`](xenontest) drives the app
in-process, with any dependency swapped for a fake:

```go
api := xenontest.New(t, app)
api.Post("/api/orders", `{"items":[]}`).
	ExpectStatus(400).
	ExpectJSON(`{"statusCode":400,"message":["items must contain at least 1 elements"],"error":"Bad Request"}`)
```

**The API spec as a check.** `app.OpenAPI()` returns the OpenAPI 3.1
document generated from the code. Committing it and diffing it in CI shows
exactly what an agent's change did to the API.

**Small, standard and documented.** Xenon uses only the Go standard
library, so what an agent knows about `net/http` and `encoding/json/v2`
applies directly. Every exported identifier has a doc comment
(`go doc -all github.com/riteshsaxena/xenon`), and the project's rule is that
every example in the guides compiles and behaves as described.

Agents working on Xenon itself should read [AGENTS.md](AGENTS.md), and the
repository has skills for [changing](.claude/skills/xenon-change/SKILL.md)
and [releasing](.claude/skills/xenon-release/SKILL.md) the framework.

## License

[MIT](LICENSE)
