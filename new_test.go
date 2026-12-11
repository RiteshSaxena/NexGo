package xenon

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

// Using Xenon without modules or dependency injection.

type plainUsers struct {
	names   []string
	inited  bool
	stopped bool
}

func (u *plainUsers) Routes(r *Router) {
	r.Prefix("/users")
	r.Get("/", Respond(func(c *Ctx) ([]string, error) { return u.names, nil }))
	r.Post("/", Handle(func(c *Ctx, in struct {
		Name string `json:"name" validate:"required"`
	}) (string, error) {
		u.names = append(u.names, in.Name)
		return in.Name, nil
	}))
}

func (u *plainUsers) OnModuleInit(context.Context) error { u.inited = true; return nil }
func (u *plainUsers) OnApplicationShutdown(context.Context, string) error {
	u.stopped = true
	return nil
}

func TestNewWithoutModules(t *testing.T) {
	users := &plainUsers{names: []string{"ada"}}
	auth := GuardFunc(func(c *Ctx) (bool, error) { return c.Header("Authorization") == "secret", nil })

	app := New(append(quiet, WithOpenAPI(OpenAPIOptions{}))...)
	app.SetGlobalPrefix("/api")
	app.Get("/health", func(c *Ctx) error { return c.Text(200, "ok") })
	app.Group("/admin", func(g *Router) {
		g.UseGuards(auth)
		g.Get("/stats", Respond(func(c *Ctx) (int, error) { return len(users.names), nil }))
	})
	app.Register(users)

	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/api/health", "", 200, "ok"},
		{"GET", "/api/users", "", 200, `["ada"]`},
		{"POST", "/api/users", `{"name":"grace"}`, 201, "grace"},
		{"POST", "/api/users", `{}`, 400, "name should not be empty"},
		{"GET", "/api/admin/stats", "", 403, "Forbidden resource"},
	} {
		code, body := call(t, app, tc.method, tc.path, tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s: %d %s, want %d containing %q", tc.method, tc.path, code, body, tc.code, tc.want)
		}
	}
	req := httptest.NewRequest("GET", "/api/admin/stats", nil)
	req.Header.Set("Authorization", "secret")
	if rec := serveReq(app, req); rec.Code != 200 || rec.Body.String() != "2" {
		t.Fatalf("guarded route: %d %s", rec.Code, rec.Body)
	}
	if !users.inited {
		t.Error("OnModuleInit did not run for a registered controller")
	}
	spec, err := app.OpenAPI()
	if err != nil || !strings.Contains(string(spec), `"/api/users"`) || !strings.Contains(string(spec), `"/api/health"`) {
		t.Errorf("spec: %v", err)
	}
	if err := app.Close(context.Background()); err != nil || !users.stopped {
		t.Errorf("shutdown hook: %v %v", err, users.stopped)
	}
}

func TestRoutesOnAppAfterInitPanic(t *testing.T) {
	app := New(quiet...)
	app.Get("/a", func(c *Ctx) error { return nil })
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(){
		"Get":      func() { app.Get("/b", func(c *Ctx) error { return nil }) },
		"Group":    func() { app.Group("/g", func(*Router) {}) },
		"Register": func() { app.Register(&plainUsers{}) },
	} {
		func() {
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), name) {
					t.Errorf("%s after Init: recovered %v", name, r)
				}
			}()
			fn()
		}()
	}
}

func TestControllerInstancesInModules(t *testing.T) {
	users := &plainUsers{names: []string{"ada"}}
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{users}}))
	app.Get("/extra", func(c *Ctx) error { return c.Text(200, "extra") }) // routes on the app work with modules too
	if code, body := call(t, app, "GET", "/users", ""); code != 200 || body != `["ada"]` {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, app, "GET", "/extra", ""); code != 200 || body != "extra" {
		t.Fatalf("%d %s", code, body)
	}
	if !users.inited {
		t.Error("OnModuleInit did not run for a controller instance")
	}
}

type needsDep struct{}

func (needsDep) CanActivate(*Ctx) (bool, error) { return true, nil }

func TestNewWithConstructorsAndMisuse(t *testing.T) {
	// Constructors without dependencies still work; with one they can't get,
	// Init fails naming it.
	app := New(quiet...)
	app.UseGlobalGuards(func(db *testDB) needsDep { return needsDep{} })
	app.Get("/x", func(c *Ctx) error { return nil })
	if err := app.Init(); err == nil || !strings.Contains(err.Error(), "testDB") {
		t.Fatalf("got %v", err)
	}

	// Option misuse panics, since New has no error to return.
	defer func() {
		r := recover()
		err, _ := r.(error)
		if err == nil || !strings.Contains(err.Error(), "WithStrictBody") {
			t.Fatalf("recovered %v", r)
		}
	}()
	New(WithStrictBody(), WithJSONCodec(otherCodec{}))
}

type testDB struct{}
