---
name: xenon-app
description: Build, extend and test Go web APIs with the Xenon framework (github.com/riteshsaxena/xenon). Use when a project imports xenon, or the user asks to add a module, controller, endpoint, DTO, validation, guard/auth, interceptor, middleware, config, OpenAPI docs or HTTP tests to a Xenon app, or to start a new Xenon service.
---

# Building apps with Xenon

Xenon apps are made of **modules**. A module registers **providers** (services
and repositories, built by constructor injection) and **controllers** (which
declare routes). Handlers receive a typed, validated input struct and return
`(T, error)`. All wiring happens at startup, so wiring mistakes show up as
errors from `xenon.Create` or `app.Init()`, never at request time.

Modules are optional. For a small service, or when the project already wires
its own dependencies, use `xenon.New()` and add routes on the app
(`app.Get(...)`, `app.Group(...)`) or `app.Register(controller)`. Follow the
project's existing style: don't introduce modules into an app built with
`New`, or the reverse.

Look up exact signatures in [reference/api.md](reference/api.md). Recipes for
guards, interceptors, pipes, filters, middleware, config, OpenAPI and tests
are in [reference/recipes.md](reference/recipes.md).

## Workflow for adding a feature

1. **Create a package per feature** (`orders/`) with these files:
   - `orders.dto.go`: input and output structs
   - `orders.service.go`: business logic
   - `orders.repository.go`: storage, behind an interface
   - `orders.controller.go`: routes
   - `orders.module.go`: the module definition
2. **Write the DTOs.** Tag where each input field comes from and how to validate it.
3. **Write providers as constructors.** Their parameters are their dependencies.
4. **Write the controller.** It's a constructor plus a `Routes(r *xenon.Router)` method.
5. **Declare the module.** Export what other modules need, and import the module from the root module.
6. **Test it** with `xenontest`, and make sure `app.Init()` succeeds.
7. **Run `go vet ./...` and `go test ./...`.**

## The pieces

```go
// orders.dto.go
type Order struct {
	ID       int    `json:"id"`
	Customer string `json:"customer"`
	Total    int64  `json:"total"`
	Status   string `json:"status"`
}

type CreateOrderDto struct {
	Customer string `json:"customer" validate:"required,min=2,max=100"`
	Total    int64  `json:"total"    validate:"min=1"`
}

type OrderIDParam struct {
	ID int `param:"id" validate:"min=1"`
}

type ListOrdersQuery struct {
	Status string `query:"status" validate:"omitempty,oneof=open paid shipped"`
	Page   int    `query:"page"  default:"1"  validate:"min=1"`
	Limit  int    `query:"limit" default:"20" validate:"min=1,max=100"`
	Since  *time.Time `query:"since"` // optional: nil when absent
}
```

```go
// orders.repository.go: depend on interfaces so tests can swap them
type OrderRepository interface {
	Get(ctx context.Context, id int) (Order, bool, error)
	Create(ctx context.Context, o Order) (Order, error)
}

func NewMemoryOrderRepository() *MemoryOrderRepository { ... }
```

```go
// orders.service.go
type OrdersService struct{ repo OrderRepository }

func NewOrdersService(repo OrderRepository) *OrdersService { return &OrdersService{repo: repo} }

func (s *OrdersService) FindOne(ctx context.Context, id int) (Order, error) {
	o, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return Order{}, err // becomes a logged 500
	}
	if !ok {
		return Order{}, xenon.NotFound("order not found") // becomes a 404 JSON error
	}
	return o, nil
}
```

```go
// orders.controller.go
type OrdersController struct{ orders *OrdersService }

func NewOrdersController(orders *OrdersService) *OrdersController {
	return &OrdersController{orders: orders}
}

func (c *OrdersController) Routes(r *xenon.Router) {
	r.Prefix("/orders")
	r.Get("/:id", xenon.Handle(c.findOne), xenon.Returns(404, xenon.ErrorBody{}))
	r.Post("/", xenon.Handle(c.create), xenon.Guards(auth.NewAuthGuard)) // POST answers 201
}

func (c *OrdersController) findOne(ctx *xenon.Ctx, p OrderIDParam) (Order, error) {
	return c.orders.FindOne(ctx.Context(), p.ID)
}

func (c *OrdersController) create(ctx *xenon.Ctx, dto CreateOrderDto) (Order, error) {
	return c.orders.Create(ctx.Context(), dto)
}
```

```go
// orders.module.go
var Module = xenon.Module(xenon.ModuleOptions{
	Name:        "OrdersModule",
	Controllers: []any{NewOrdersController},
	Providers: []any{
		NewOrdersService,
		xenon.Provide[OrderRepository](NewMemoryOrderRepository), // bind an implementation to the interface
	},
	Exports: []any{NewOrdersService}, // visible to modules that import this one
})
```

```go
// main.go
var AppModule = xenon.Module(xenon.ModuleOptions{
	Name:    "AppModule",
	Imports: []*xenon.ModuleDef{config.Module, orders.Module},
})

// config/config.go: create the config module once, in a variable.
// var Module = xenon.ConfigModule[Config](xenon.EnvFiles(".env"))

// NewApp holds all global setup so main and tests share it.
func NewApp(opts ...xenon.Option) (*xenon.App, error) {
	app, err := xenon.Create(AppModule, opts...)
	if err != nil {
		return nil, err
	}
	app.SetGlobalPrefix("/api")
	app.Use(xenon.RequestID(), xenon.RequestLogger())
	return app, nil
}
```

## Handler shapes

| Shape | Wrap with | Use for |
|---|---|---|
| `func(*xenon.Ctx, In) (Out, error)` | `xenon.Handle(fn)` | Typed input: bound, converted, validated |
| `func(*xenon.Ctx) (Out, error)` | `xenon.Respond(fn)` | No input |
| `func(*xenon.Ctx) error` | nothing | Writing the response yourself (`c.JSON`, `c.Text`, `c.Blob`, `c.NoContent`) |
| `http.Handler`, `http.HandlerFunc` | nothing | Existing `net/http` code |

- **Results:** `Out` is written as JSON, a `string` as `text/plain`, and `[]byte` as `application/octet-stream`. A type with `Respond(c, status) error` writes itself.
- **Status:** the default is `201` for POST and `200` otherwise. Change it with `xenon.HTTPCode(204)`. A 204 sends no body.
- **Errors:** return `xenon.NotFound(msg)`, `xenon.BadRequest`, `Unauthorized`, `Forbidden`, `Conflict`, `UnprocessableEntity`, `TooManyRequests`, or `xenon.NewHTTPError(status, msg)`. They become `{"statusCode":404,"message":"...","error":"Not Found"}`. Any other error becomes a logged 500 with a generic message.

## Input tags

| Tag | Source |
|---|---|
| `param:"id"` | path `:id` |
| `query:"page"` | query string. Slices collect repeated keys (`?id=1&id=2`). |
| `header:"X-Trace-Id"` | request header |
| *(none)* | JSON body, matched by `json` tag. Matching is **case-sensitive**, and unknown keys are ignored. |
| `default:"20"` | used when the value is missing or empty. On a slice `query` field: a comma list, `default:"a,b"`. |
| `validate:"..."` | `required`, `omitempty`, `min=`, `max=`, `len=`, `email`, `url`, `uuid`, `oneof=a b`, `datetime=2006-01-02` |
| `message:"..."` | replaces the messages of that field's rules |

- **Field types:** string, bool, ints, uints, floats, `time.Duration`, any `encoding.TextUnmarshaler` (`time.Time`, UUIDs), pointers to these (optional, so `nil` when absent), and slices of these for `query`.
- **Pointer fields** take value rules on what they point to; `nil` passes (`validate:"omitempty,min=1"` on `*int`), and `required` rejects `nil`. Use them for optional inputs and PATCH bodies.
- **Unknown JSON keys** are ignored. `xenon.WithStrictBody()` rejects them as a validation error (rule `unknown`).
- **Validation errors** are collected into a `*xenon.ValidationError` (`Errors []FieldError{Field, In, Rule, Param, Message}`), sent by default as a 400 with a `message` list. Wrong value types (rule `type`), malformed JSON (rule `json`) and unconvertible params/queries/headers are validation errors too. `xenon.WithValidationStatus(422)` changes the status; a filter using `errors.As(err, &ve)` can send any format, and `In` ("path", "query", "header", "body") lets it, say, turn a bad path ID into a 404.
- **Fixed timestamp formats** (`…11.440Z`): set them once in a custom codec with `json.WithMarshalers` (see the timestamps recipe), not with wrapper types.
- **PATCH bodies:** use `xenon.Optional[T]` to tell a left-out key (`!Present`) from `null` (`Null`). Rules apply to `Value` when one was sent.
- **Nested structs**, `*struct`, `[]struct` and `[]*struct` are validated recursively.
- **Custom checks:** give the DTO a `Validate() error` method returning `xenon.NewValidationError(xenon.FieldError{...})`, or use a pipe.
- **Source tags** (`param`, `query`, `header`) work on fields of the input struct or of structs embedded by value (exported or not), never inside a named nested struct field or an embedded pointer. `param` names must exist in the route path. Startup fails otherwise, as it does for a `default` that doesn't convert or breaks the field's own rules.

## Rules that prevent most mistakes

- **Never keep `*xenon.Ctx`** after the handler returns: it's pooled. Copy values before starting goroutines, and use `ctx.Context()` for cancellation.
- **Do all global setup** (`SetGlobalPrefix`, `Use`, `UseGlobal*`) after `Create` and before `Init`/`Listen`/the first request. Calling them later panics.
- **Providers, guards and interceptors are singletons** shared by concurrent requests. Keep them stateless, or protect their state with locks.
- **Global guards also protect `/openapi.json` and `/docs`.** Make your auth guard skip them (check `c.RoutePath()`) if the docs should stay public.
- **Per-request data** (the current user) goes in `c.Set("user", u)`, read with `xenon.Local[*User](c, "user")`.
- **Global enhancers and global middleware** get dependencies from the **root** module. Controller- and route-level ones get them from the controller's module.
- **Two imports exporting different providers for the same type** make `Create` fail. Import only one, or bind one under another token.
- **Provider visibility:** a module sees its own providers, its imports' exports, and global modules' exports. A "can't resolve dependencies" error names the constructor, the missing argument and its index, and the module. Fix it by registering the provider, exporting it, or importing its module.
- **Interface tokens:** `xenon.Provide[Iface](ctor)` registers under the interface. Consumers must take the interface type, not the concrete type.
- **`xenon.Override[T]`** must use the exact registered token (`UserRepository` vs `*MemoryRepo`, `*Config` vs `Config`). An unknown token makes `Create` fail.
- **The body cannot set** `param`, `query` or `header` fields. Don't rely on it.
- **CORS** with `AllowCredentials: true` needs explicit `Origins`; otherwise it panics at startup.
- **Bodies over 4 MiB get 413.** Change the limit with `xenon.WithMaxBodySize(n)`, or per route with `xenon.BodyLimit(n)`.

## Verify your work

```go
func TestOrders(t *testing.T) {
	app, err := NewApp(xenon.WithLogger(slog.New(slog.DiscardHandler)), xenon.WithQuietRoutes(),
		xenon.Override(&config.Config{Port: 3000}))
	if err != nil {
		t.Fatal(err)
	}
	api := xenontest.New(t, app) // runs Init: route and validation-tag errors fail here

	api.Get("/api/orders/1").ExpectStatus(404)
	api.Post("/api/orders", orders.CreateOrderDto{Customer: "Ada", Total: 500}).
		Bearer("test-token").
		ExpectStatus(201).
		ExpectJSON(`{"id":1,"customer":"Ada","total":500,"status":"open"}`)
}
```

Then run `go vet ./...` and `go test ./...`. Check `app.Routes()` or the
startup "Mapped route" logs to confirm paths. With `xenon.WithOpenAPI`, open
`/docs` to see the API as clients will.
