package nexgo

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

var quiet = []Option{WithLogger(slog.New(slog.DiscardHandler)), WithQuietRoutes()}

func mustApp(t testing.TB, root *ModuleDef, opts ...Option) *App {
	t.Helper()
	app, err := Create(root, append(append([]Option{}, quiet...), opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func call(t testing.TB, h http.Handler, method, path, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, strings.TrimSpace(string(b))
}

// ---- DI ----

type DB struct{ name string }
type Repo struct{ db *DB }
type Service struct{ repo *Repo }

func NewDB() *DB                  { return &DB{name: "main"} }
func NewRepo(db *DB) *Repo        { return &Repo{db: db} }
func NewService(r *Repo) *Service { return &Service{repo: r} }

func TestDIResolvesAcrossModules(t *testing.T) {
	dbMod := Module(ModuleOptions{Name: "DBModule", Providers: []any{NewDB}, Exports: []any{NewDB}})
	repoMod := Module(ModuleOptions{Name: "RepoModule", Imports: []*ModuleDef{dbMod}, Providers: []any{NewRepo}, Exports: []any{NewRepo}})
	// dbMod imported twice: must still be a single instance.
	app := mustApp(t, Module(ModuleOptions{Imports: []*ModuleDef{repoMod, dbMod}, Providers: []any{NewService}}))
	svc := MustGet[*Service](app)
	if svc.repo.db != MustGet[*DB](app) {
		t.Fatal("DB should be a singleton")
	}
}

func TestDIMissingDependencyMessage(t *testing.T) {
	dbMod := Module(ModuleOptions{Name: "DBModule", Providers: []any{NewDB}}) // not exported
	_, err := Create(Module(ModuleOptions{Name: "AppModule", Imports: []*ModuleDef{dbMod}, Providers: []any{NewRepo}}), quiet...)
	if err == nil || !strings.Contains(err.Error(), "can't resolve dependencies of *nexgo.Repo (?)") ||
		!strings.Contains(err.Error(), "AppModule") {
		t.Fatalf("unexpected error: %v", err)
	}
}

type A struct{}
type B struct{}

func TestDICircularDependency(t *testing.T) {
	_, err := Create(Module(ModuleOptions{Providers: []any{
		func(*B) *A { return &A{} },
		func(*A) *B { return &B{} },
	}}), quiet...)
	if err == nil || !strings.Contains(err.Error(), "circular dependency") {
		t.Fatalf("expected cycle error, got %v", err)
	}
}

func TestDIConstructorError(t *testing.T) {
	_, err := Create(Module(ModuleOptions{Providers: []any{
		func() (*DB, error) { return nil, errors.New("connection refused") },
	}}), quiet...)
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("got %v", err)
	}
}

type Greeter interface{ Greet() string }
type english struct{}

func (english) Greet() string { return "hello" }

func TestDIInterfaceTokenGlobalAndOverride(t *testing.T) {
	shared := Module(ModuleOptions{Global: true, Providers: []any{Provide[Greeter](english{})}, Exports: []any{Token[Greeter]()}})
	feature := Module(ModuleOptions{Providers: []any{func(g Greeter) *Service { _ = g.Greet(); return &Service{} }}})
	app := mustApp(t, Module(ModuleOptions{Imports: []*ModuleDef{shared, feature}}))
	if MustGet[Greeter](app).Greet() != "hello" {
		t.Fatal("wrong greeter")
	}
}

type hooks struct {
	name string
	log  *[]string
}

func (h *hooks) OnModuleInit(context.Context) error {
	*h.log = append(*h.log, h.name+".init")
	return nil
}
func (h *hooks) OnApplicationBootstrap(context.Context) error {
	*h.log = append(*h.log, h.name+".bootstrap")
	return nil
}
func (h *hooks) OnModuleDestroy(context.Context) error {
	*h.log = append(*h.log, h.name+".destroy")
	return nil
}
func (h *hooks) OnApplicationShutdown(context.Context, string) error {
	*h.log = append(*h.log, h.name+".shutdown")
	return nil
}

type first struct{ *hooks }
type second struct{ *hooks }

func TestLifecycleOrder(t *testing.T) {
	var log []string
	app := mustApp(t, Module(ModuleOptions{Providers: []any{
		func() *first { return &first{&hooks{"first", &log}} },
		func(*first) *second { return &second{&hooks{"second", &log}} },
	}}))
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	if err := app.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := "first.init second.init first.bootstrap second.bootstrap second.destroy first.destroy second.shutdown first.shutdown"
	if got := strings.Join(log, " "); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// ---- HTTP pipeline ----

type pipelineCtrl struct{ trace *[]string }

func (p *pipelineCtrl) Routes(r *Router) {
	tr := func(s string) { *p.trace = append(*p.trace, s) }
	r.Prefix("items")
	r.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error { tr("mw"); return next(c) }
	})
	r.UseGuards(func(c *Ctx) (bool, error) { tr("guard"); return c.Header("X-Deny") == "", nil })
	r.UseInterceptors(InterceptorFunc(func(c *Ctx, next CallHandler) (any, error) {
		tr("icpt:before")
		res, err := next(c)
		tr("icpt:after")
		return res, err
	}))
	r.Get("/:id", Handle(func(c *Ctx, in struct {
		ID   int      `param:"id"`
		Tags []string `query:"tag"`
	}) (itemOut, error) {
		tr("handler")
		return itemOut{in.ID, in.Tags}, nil
	}))
	r.Get("/boom/panic", func(c *Ctx) error { panic("kaboom") })
	r.Get("/boom/error", func(c *Ctx) error { return errors.New("db is down") },
		Filters(FilterFunc(func(c *Ctx, err error) error {
			return c.JSON(503, map[string]string{"error": "handled: " + err.Error()})
		})))
	r.Get("/files/*path", func(c *Ctx) error { return c.Text(200, c.Param("path")) })
	r.Get("/me", func(c *Ctx) error { return c.Text(200, "me") })
}

func TestPipelineOrderAndFeatures(t *testing.T) {
	var trace []string
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() *pipelineCtrl { return &pipelineCtrl{&trace} }}}))
	app.UseGlobalInterceptors(InterceptorFunc(func(c *Ctx, next CallHandler) (any, error) {
		trace = append(trace, "global")
		return next(c)
	}))

	code, body := call(t, app, "GET", "/items/5?tag=a&tag=b", "")
	if code != 200 || body != `{"id":5,"tags":["a","b"]}` {
		t.Fatalf("got %d %s", code, body)
	}
	if got := strings.Join(trace, ","); got != "mw,guard,global,icpt:before,handler,icpt:after" {
		t.Fatalf("pipeline order: %s", got)
	}

	checks := []struct{ path, want string }{
		{"/items/boom/panic", `500 {"statusCode":500,"message":"Internal server error","error":"Internal Server Error"}`},
		{"/items/boom/error", `503 {"error":"handled: db is down"}`},
		{"/items/files/a/b/c.txt", `200 a/b/c.txt`},
		{"/items/me", `200 me`}, // static beats :id
	}
	for _, c := range checks {
		code, body := call(t, app, "GET", c.path, "")
		if got := strconv.Itoa(code) + " " + body; got != c.want {
			t.Errorf("%s: got %q want %q", c.path, got, c.want)
		}
	}

	req := httptest.NewRequest("GET", "/items/1", nil)
	req.Header.Set("X-Deny", "1")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("guard should deny, got %d", rec.Code)
	}
}

type echoDTO struct {
	Name    string `json:"name" validate:"required"`
	Address struct {
		City string `json:"city" validate:"required"`
	} `json:"address"`
}

func TestBodyValidationAndMediaType(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/echo", Handle(func(c *Ctx, in echoDTO) (echoDTO, error) { return in, nil }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))

	code, body := call(t, app, "POST", "/echo", `{"name":"x","address":{"city":"Pune"}}`)
	if code != 201 || body != `{"name":"x","address":{"city":"Pune"}}` {
		t.Fatalf("got %d %s", code, body)
	}
	code, body = call(t, app, "POST", "/echo", `{"address":{}}`)
	if code != 400 || body != `{"statusCode":400,"message":["name should not be empty","address.city should not be empty"],"error":"Bad Request"}` {
		t.Fatalf("got %d %s", code, body)
	}
	code, _ = call(t, app, "POST", "/echo", `{not json`)
	if code != 400 {
		t.Fatalf("bad json should be 400, got %d", code)
	}
	req := httptest.NewRequest("POST", "/echo", strings.NewReader("name=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != 415 {
		t.Fatalf("expected 415, got %d", rec.Code)
	}
}

type ctrlFunc func(r *Router)

func (f ctrlFunc) Routes(r *Router) { f(r) }

func TestFromHTTPMiddleware(t *testing.T) {
	std := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Block") != "" {
				http.Error(w, "blocked", 418)
				return
			}
			w.Header().Set("X-Std", "1")
			next.ServeHTTP(w, r)
		})
	}
	ctrl := ctrlFunc(func(r *Router) { r.Get("/", func(c *Ctx) error { return c.Text(200, "ok") }) })
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(FromHTTP(std))

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 200 || rec.Header().Get("X-Std") != "1" || rec.Body.String() != "ok" {
		t.Fatalf("got %d %q %v", rec.Code, rec.Body.String(), rec.Header())
	}
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Block", "1")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != 418 {
		t.Fatalf("expected 418, got %d", rec.Code)
	}
}

func TestRouterConflicts(t *testing.T) {
	var rt router
	if err := rt.add("GET", "/users/:id", &route{}); err != nil {
		t.Fatal(err)
	}
	if err := rt.add("GET", "/users/:name/posts", &route{}); err == nil {
		t.Fatal("expected param-name conflict")
	}
	if err := rt.add("GET", "/users/:id", &route{}); err == nil {
		t.Fatal("expected duplicate route error")
	}
}

type itemOut struct {
	ID   int      `json:"id"`
	Tags []string `json:"tags"`
}
