# NexGo recipes

Copy-ready patterns. Each compiles against the NexGo version this skill
ships with.

## Authentication guard with injected dependencies

```go
type AuthGuard struct{ tokens *TokenService }

func NewAuthGuard(tokens *TokenService) *AuthGuard { return &AuthGuard{tokens: tokens} }

func (g *AuthGuard) CanActivate(c *nexgo.Ctx) (bool, error) {
	token, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	if !ok {
		return false, nexgo.Unauthorized("missing bearer token") // 401 instead of the default 403
	}
	user, err := g.tokens.Verify(c.Context(), token)
	if err != nil {
		return false, nexgo.Unauthorized("invalid token")
	}
	c.Set("user", user) // read later with nexgo.Local[*User](c, "user")
	return true, nil
}

// Documents every protected route as requiring the "bearer" OpenAPI scheme.
func (g *AuthGuard) OpenAPISecurity() string { return "bearer" }
```

Use it per route (`nexgo.Guards(NewAuthGuard)`), per group
(`g.UseGuards(NewAuthGuard)`) or globally (`app.UseGlobalGuards(NewAuthGuard)`).
Passing the constructor lets NexGo inject `*TokenService` from the module.

## Role checks with route metadata

```go
func Roles(roles ...string) nexgo.RouteOption { return nexgo.Meta("roles", roles) }

var RolesGuard = nexgo.GuardFunc(func(c *nexgo.Ctx) (bool, error) {
	required, _ := c.Meta("roles").([]string)
	if len(required) == 0 {
		return true, nil
	}
	user, ok := nexgo.Local[*User](c, "user")
	return ok && slices.Contains(required, user.Role), nil
})

// r.UseGuards(NewAuthGuard, RolesGuard)
// r.Delete("/:id", nexgo.Handle(c.remove), Roles("admin"), nexgo.HTTPCode(204))
```

## Interceptor: timing, caching, mapping results

```go
type Timing struct{}

func (Timing) Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
	start := time.Now()
	res, err := next(c) // skip calling next to short-circuit (e.g. return a cached value)
	c.SetHeader("X-Response-Time", time.Since(start).String())
	return res, err
}
```

## Pipe: normalize input after validation

```go
var TrimStrings = nexgo.PipeFunc(func(c *nexgo.Ctx, v any) error {
	if dto, ok := v.(*CreateOrderDto); ok { // v is a pointer to the DTO
		dto.Customer = strings.TrimSpace(dto.Customer)
	}
	return nil
})
```

For checks across several fields, give the DTO a method instead:

```go
func (d *DateRange) Validate() error {
	if d.To.Before(d.From) {
		return nexgo.BadRequest("to must be after from")
	}
	return nil
}
```

## Exception filter: map domain errors to HTTP

```go
var ErrInsufficientFunds = errors.New("insufficient funds")

var DomainErrors = nexgo.FilterFunc(func(c *nexgo.Ctx, err error) error {
	if errors.Is(err, ErrInsufficientFunds) {
		return nexgo.UnprocessableEntity("insufficient funds") // hand a new error to the next filter
	}
	return err // not ours: pass it on
})

// app.UseGlobalFilters(DomainErrors)
```

Return `nil` only after writing a response yourself (`c.JSON(...)`).

## Your own validation error format, with 422

```go
type apiError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

var ValidationFormat = nexgo.FilterFunc(func(c *nexgo.Ctx, err error) error {
	var ve *nexgo.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	out := make([]apiError, len(ve.Errors))
	for i, f := range ve.Errors {
		out[i] = apiError{Field: f.Field, Message: f.Message}
	}
	return c.JSON(ve.Status, map[string]any{"errors": out})
})

// nexgo.Create(AppModule, nexgo.WithValidationStatus(422), nexgo.WithStrictBody())
// app.UseGlobalFilters(ValidationFormat)
```

## PATCH: absent vs null

```go
type UpdateTaskDto struct {
	DueDate    nexgo.Optional[string] `json:"dueDate" validate:"datetime=2006-01-02" message:"Due date must use YYYY-MM-DD"`
	AssigneeID nexgo.Optional[int]    `json:"assigneeId" validate:"min=1"`
}

// !in.DueDate.Present: keep; in.DueDate.Null: clear; else set in.DueDate.Value
```

## Middleware with dependencies

```go
type RateLimit struct{ limiter *Limiter }

func NewRateLimit(l *Limiter) *RateLimit { return &RateLimit{limiter: l} }

func (m *RateLimit) Wrap(next nexgo.HandlerFunc) nexgo.HandlerFunc {
	return func(c *nexgo.Ctx) error {
		if !m.limiter.Allow(c.Request.RemoteAddr) {
			return nexgo.TooManyRequests("slow down")
		}
		return next(c)
	}
}

// app.Use(NewRateLimit) or r.Use(NewRateLimit)
```

Standard `net/http` middleware works with `nexgo.FromHTTP(mw)`, but native
middleware is faster.

## Typed configuration

```go
type Config struct {
	Port        int           `env:"PORT" default:"3000" validate:"min=1,max=65535"`
	DatabaseURL string        `env:"DATABASE_URL" validate:"required,url"`
	Timeout     time.Duration `env:"TIMEOUT" default:"5s"`
	Origins     []string      `env:"CORS_ORIGINS"` // comma-separated
}

// Once, in a variable: var ConfigModule = nexgo.ConfigModule[Config](nexgo.EnvFiles(".env"))
// Root module:         Imports: []*nexgo.ModuleDef{ConfigModule}
// Anywhere: func NewDB(cfg *Config) (*DB, error)
// In main:  cfg := nexgo.MustGet[*Config](app); app.Listen(":" + strconv.Itoa(cfg.Port))
```

`Create` fails with every invalid or missing variable listed.

## Database lifecycle

```go
type Database struct{ pool *Pool }

func NewDatabase(cfg *Config) (*Database, error) {
	pool, err := OpenPool(cfg.DatabaseURL)
	return &Database{pool: pool}, err
}

func (d *Database) OnModuleInit(ctx context.Context) error { return d.pool.Ping(ctx) }

func (d *Database) OnApplicationShutdown(ctx context.Context, signal string) error {
	d.pool.Close()
	return nil
}
```

## OpenAPI and docs

```go
app, err := nexgo.Create(AppModule, nexgo.WithOpenAPI(nexgo.OpenAPIOptions{
	Title:           "Orders API",
	Version:         "1.0.0",
	SecuritySchemes: map[string]nexgo.SecurityScheme{"bearer": nexgo.BearerAuth("JWT")},
}))
// Serves /openapi.json and /docs. Everything is inferred from typed handlers.
// Refine with route options:
// r.Get("/:id", nexgo.Handle(c.findOne), nexgo.Summary("Get an order"), nexgo.Returns(404, nexgo.ErrorBody{}))
```

Add `doc:"..."` struct tags for field descriptions. Raw
`func(*Ctx) error` handlers get no schemas, so prefer `Handle`/`Respond`.

## Tests

```go
func newTestAPI(t *testing.T, opts ...nexgo.Option) *nexgotest.Client {
	t.Helper()
	opts = append(opts, nexgo.WithLogger(slog.New(slog.DiscardHandler)), nexgo.WithQuietRoutes())
	app, err := NewApp(opts...) // the same setup function main uses
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return nexgotest.New(t, app)
}

type fakeRepo struct{ orders.OrderRepository } // embed: unimplemented methods panic if called

func (fakeRepo) Get(context.Context, int) (orders.Order, bool, error) {
	return orders.Order{ID: 7, Customer: "Fake"}, true, nil
}

func TestGetOrder(t *testing.T) {
	api := newTestAPI(t, nexgo.Override[orders.OrderRepository](fakeRepo{}))
	api.Get("/api/orders/7").ExpectStatus(200).ExpectJSON(`{"id":7,"customer":"Fake","total":0,"status":""}`)
	api.Get("/api/orders/abc").ExpectStatus(400).ExpectBodyContains("id must be a valid int")
}
```

`ExpectJSON` ignores key order. Pass a JSON string or a value. Fixtures can
also be structs: `ExpectJSON(orders.Order{ID: 7})`.
