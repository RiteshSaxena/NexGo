# Xenon recipes

Copy-ready patterns. Each compiles against the Xenon version this skill
ships with.

## Authentication guard with injected dependencies

```go
type AuthGuard struct{ tokens *TokenService }

func NewAuthGuard(tokens *TokenService) *AuthGuard { return &AuthGuard{tokens: tokens} }

func (g *AuthGuard) CanActivate(c *xenon.Ctx) (bool, error) {
	token, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	if !ok {
		return false, xenon.Unauthorized("missing bearer token") // 401 instead of the default 403
	}
	user, err := g.tokens.Verify(c.Context(), token)
	if err != nil {
		return false, xenon.Unauthorized("invalid token")
	}
	c.Set("user", user) // read later with xenon.Local[*User](c, "user")
	return true, nil
}

// Documents every protected route as requiring the "bearer" OpenAPI scheme.
func (g *AuthGuard) OpenAPISecurity() string { return "bearer" }
```

Use it per route (`xenon.Guards(NewAuthGuard)`), per group
(`g.UseGuards(NewAuthGuard)`) or globally (`app.UseGlobalGuards(NewAuthGuard)`).
Passing the constructor lets Xenon inject `*TokenService` from the module.

## Role checks with route metadata

```go
func Roles(roles ...string) xenon.RouteOption { return xenon.Meta("roles", roles) }

var RolesGuard = xenon.GuardFunc(func(c *xenon.Ctx) (bool, error) {
	required, _ := c.Meta("roles").([]string)
	if len(required) == 0 {
		return true, nil
	}
	user, ok := xenon.Local[*User](c, "user")
	return ok && slices.Contains(required, user.Role), nil
})

// r.UseGuards(NewAuthGuard, RolesGuard)
// r.Delete("/:id", xenon.Handle(c.remove), Roles("admin"), xenon.HTTPCode(204))
```

## Interceptor: timing, caching, mapping results

```go
type Timing struct{}

func (Timing) Intercept(c *xenon.Ctx, next xenon.CallHandler) (any, error) {
	start := time.Now()
	res, err := next(c) // skip calling next to short-circuit (e.g. return a cached value)
	c.SetHeader("X-Response-Time", time.Since(start).String())
	return res, err
}
```

## Pipe: normalize input after validation

```go
var TrimStrings = xenon.PipeFunc(func(c *xenon.Ctx, v any) error {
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
		return xenon.BadRequest("to must be after from")
	}
	return nil
}
```

## Exception filter: map domain errors to HTTP

```go
var ErrInsufficientFunds = errors.New("insufficient funds")

var DomainErrors = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	if errors.Is(err, ErrInsufficientFunds) {
		return xenon.UnprocessableEntity("insufficient funds") // hand a new error to the next filter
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

var ValidationFormat = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	var ve *xenon.ValidationError
	if !errors.As(err, &ve) {
		return err
	}
	out := make([]apiError, len(ve.Errors))
	for i, f := range ve.Errors {
		out[i] = apiError{Field: f.Field, Message: f.Message}
	}
	return c.JSON(ve.Status, map[string]any{"errors": out})
})

// xenon.Create(AppModule, xenon.WithValidationStatus(422), xenon.WithStrictBody())
// app.UseGlobalFilters(ValidationFormat)
```

## A bad path ID as 404

```go
var NotFoundForBadIDs = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	var ve *xenon.ValidationError
	if errors.As(err, &ve) && len(ve.Errors) == 1 && ve.Errors[0].In == "path" && ve.Errors[0].Rule == "type" {
		return xenon.NotFound("Resource was not found")
	}
	return err
})

// app.UseGlobalFilters(NotFoundForBadIDs, ValidationFormat): the first filter to handle the error wins
```

## Timestamps with exactly three fractional digits

```go
type appJSON struct{}

var encodeTimes = json.JoinOptions(
	jsontext.AllowInvalidUTF8(true),
	json.WithMarshalers(json.MarshalToFunc(func(enc *jsontext.Encoder, t time.Time) error {
		return enc.WriteToken(jsontext.String(t.UTC().Format("2006-01-02T15:04:05.000Z07:00")))
	})),
)

func (appJSON) Encode(w io.Writer, v any) error       { return json.MarshalWrite(w, v, encodeTimes) }
func (appJSON) Decode(r io.Reader, v any) error       { return json.UnmarshalRead(r, v) }
func (appJSON) DecodeStrict(r io.Reader, v any) error { // for WithStrictBody
	return json.UnmarshalRead(r, v, json.RejectUnknownMembers(true))
}

// xenon.Create(AppModule, xenon.WithJSONCodec(appJSON{}), xenon.WithStrictBody())
```

## PATCH: absent vs null

```go
type UpdateTaskDto struct {
	DueDate    xenon.Optional[string] `json:"dueDate" validate:"datetime=2006-01-02" message:"Due date must use YYYY-MM-DD"`
	AssigneeID xenon.Optional[int]    `json:"assigneeId" validate:"min=1"`
}

// !in.DueDate.Present: keep; in.DueDate.Null: clear; else set in.DueDate.Value
```

## Middleware with dependencies

```go
type RateLimit struct{ limiter *Limiter }

func NewRateLimit(l *Limiter) *RateLimit { return &RateLimit{limiter: l} }

func (m *RateLimit) Wrap(next xenon.HandlerFunc) xenon.HandlerFunc {
	return func(c *xenon.Ctx) error {
		if !m.limiter.Allow(c.Request.RemoteAddr) {
			return xenon.TooManyRequests("slow down")
		}
		return next(c)
	}
}

// app.Use(NewRateLimit) or r.Use(NewRateLimit)
```

Standard `net/http` middleware works with `xenon.FromHTTP(mw)`, but native
middleware is faster.

## Typed configuration

```go
type Config struct {
	Port        int           `env:"PORT" default:"3000" validate:"min=1,max=65535"`
	DatabaseURL string        `env:"DATABASE_URL" validate:"required,url"`
	Timeout     time.Duration `env:"TIMEOUT" default:"5s"`
	Origins     []string      `env:"CORS_ORIGINS"` // comma-separated
}

// Once, in a variable: var ConfigModule = xenon.ConfigModule[Config](xenon.EnvFiles(".env"))
// Root module:         Imports: []*xenon.ModuleDef{ConfigModule}
// Anywhere: func NewDB(cfg *Config) (*DB, error)
// In main:  cfg := xenon.MustGet[*Config](app); app.Listen(":" + strconv.Itoa(cfg.Port))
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
app, err := xenon.Create(AppModule, xenon.WithOpenAPI(xenon.OpenAPIOptions{
	Title:           "Orders API",
	Version:         "1.0.0",
	SecuritySchemes: map[string]xenon.SecurityScheme{"bearer": xenon.BearerAuth("JWT")},
}))
// Serves /openapi.json and /docs. Everything is inferred from typed handlers.
// Refine with route options:
// r.Get("/:id", xenon.Handle(c.findOne), xenon.Summary("Get an order"), xenon.Returns(404, xenon.ErrorBody{}))
```

Add `doc:"..."` struct tags for field descriptions. Raw
`func(*Ctx) error` handlers get no schemas, so prefer `Handle`/`Respond`.

## Tests

```go
func newTestAPI(t *testing.T, opts ...xenon.Option) *xenontest.Client {
	t.Helper()
	opts = append(opts, xenon.WithLogger(slog.New(slog.DiscardHandler)), xenon.WithQuietRoutes())
	app, err := NewApp(opts...) // the same setup function main uses
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return xenontest.New(t, app)
}

type fakeRepo struct{ orders.OrderRepository } // embed: unimplemented methods panic if called

func (fakeRepo) Get(context.Context, int) (orders.Order, bool, error) {
	return orders.Order{ID: 7, Customer: "Fake"}, true, nil
}

func TestGetOrder(t *testing.T) {
	api := newTestAPI(t, xenon.Override[orders.OrderRepository](fakeRepo{}))
	api.Get("/api/orders/7").ExpectStatus(200).ExpectJSON(`{"id":7,"customer":"Fake","total":0,"status":""}`)
	api.Get("/api/orders/abc").ExpectStatus(400).ExpectBodyContains("id must be a valid int")
}
```

`ExpectJSON` ignores key order. Pass a JSON string or a value. Fixtures can
also be structs: `ExpectJSON(orders.Order{ID: 7})`.
