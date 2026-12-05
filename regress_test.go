package nexgo

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Regression tests for bugs found in v0.1.0.

func serveReq(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// --- Enhancer constructors built from closures must not share one instance.

type roleGuard struct{ role string }

func (g *roleGuard) CanActivate(c *Ctx) (bool, error) { return c.Header("X-Role") == g.role, nil }

func RoleGuard(role string) func(*DB) *roleGuard {
	return func(*DB) *roleGuard { return &roleGuard{role: role} }
}

func TestClosureEnhancersDoNotCollide(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		ok := func(c *Ctx) error { return c.Text(200, "ok") }
		r.Get("/admin", ok, Guards(RoleGuard("admin")))
		r.Get("/user", ok, Guards(RoleGuard("user")))
	})
	app := mustApp(t, Module(ModuleOptions{Providers: []any{NewDB}, Controllers: []any{func() ctrlFunc { return ctrl }}}))
	for _, tc := range []struct {
		path, role string
		want       int
	}{{"/admin", "admin", 200}, {"/admin", "user", 403}, {"/user", "user", 200}, {"/user", "admin", 403}} {
		req := httptest.NewRequest("GET", tc.path, nil)
		req.Header.Set("X-Role", tc.role)
		if got := serveReq(app, req).Code; got != tc.want {
			t.Errorf("%s as %s: got %d want %d", tc.path, tc.role, got, tc.want)
		}
	}
}

// --- The JSON body must not be able to set header/query/param fields.

type spoofDTO struct {
	UserID  string   `header:"X-User"`
	IsAdmin bool     `header:"X-Admin"`
	Page    int      `query:"page"`
	Tags    []string `query:"tag"`
	Name    string   `json:"name"`
}

func TestBodyCannotSetSourceTaggedFields(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/", Handle(func(c *Ctx, in spoofDTO) (spoofDTO, error) { return in, nil }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	code, body := call(t, app, "POST", "/", `{"UserID":"victim","IsAdmin":true,"Page":9,"Tags":["x"],"name":"n"}`)
	if code != 201 || body != `{"UserID":"","IsAdmin":false,"Page":0,"Tags":[],"name":"n"}` {
		t.Fatalf("got %d %s", code, body)
	}
}

// --- net/http middleware that runs the handler on another goroutine
// (http.TimeoutHandler) must not let it use a Ctx returned to the pool.

func TestFromHTTPTimeoutHandlerDoesNotReusePooledCtx(t *testing.T) {
	var wg sync.WaitGroup
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/slow/:id", func(c *Ctx) error {
			defer wg.Done()
			time.Sleep(30 * time.Millisecond)
			c.Set("k", c.Param("id")) // touches Ctx after the timeout fired
			return c.Text(200, c.Param("id"))
		})
		r.Get("/fast/:id", func(c *Ctx) error { c.Set("k", c.Param("id")); return c.Text(200, c.Param("id")) })
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(FromHTTP(func(h http.Handler) http.Handler { return http.TimeoutHandler(h, 5*time.Millisecond, "timeout") }))

	wg.Add(1)
	if rec := serveReq(app, httptest.NewRequest("GET", "/slow/1", nil)); rec.Code != 503 {
		t.Fatalf("expected timeout 503, got %d", rec.Code)
	}
	var bad atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			rec := serveReq(app, httptest.NewRequest("GET", "/fast/2", nil))
			if rec.Body.String() != "2" {
				bad.Add(1)
			}
		}
	}()
	wg.Wait()
	<-done
	if bad.Load() > 0 {
		t.Fatalf("%d fast responses were corrupted", bad.Load())
	}
}

// --- CORS must not reflect arbitrary origins with credentials.

func TestCORSCredentialsRequireExplicitOrigins(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected CORS to panic for AllowCredentials with wildcard origins")
		}
	}()
	CORS(CORSOptions{AllowCredentials: true})
}

// --- Global enhancers resolve once, in the root module's scope.

type Secret struct{ v string }
type secretGuard struct{}

func (secretGuard) CanActivate(*Ctx) (bool, error) { return true, nil }

func TestGlobalEnhancersResolveInRootScopeOnce(t *testing.T) {
	var built atomic.Int32
	feature := func(name string) *ModuleDef {
		ctrl := ctrlFunc(func(r *Router) { r.Get("/"+name, func(c *Ctx) error { return c.Text(200, name) }) })
		return Module(ModuleOptions{Name: name, Controllers: []any{func() ctrlFunc { return ctrl }}})
	}
	root := Module(ModuleOptions{
		Providers: []any{func() *Secret { return &Secret{"s"} }}, // not exported: invisible to features
		Imports:   []*ModuleDef{feature("a"), feature("b")},
	})
	app := mustApp(t, root)
	app.UseGlobalGuards(func(s *Secret) *secretGuard { built.Add(1); return &secretGuard{} })
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	if built.Load() != 1 {
		t.Fatalf("global guard built %d times, want 1", built.Load())
	}
}

// --- Enhancers built from constructors get OnModuleInit.

type initGuard struct{ inited *atomic.Bool }

func (g *initGuard) CanActivate(*Ctx) (bool, error)     { return true, nil }
func (g *initGuard) OnModuleInit(context.Context) error { g.inited.Store(true); return nil }

func TestConstructedEnhancersGetOnModuleInit(t *testing.T) {
	var inited atomic.Bool
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/", func(c *Ctx) error { return nil }, Guards(func() *initGuard { return &initGuard{&inited} }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	if !inited.Load() {
		t.Fatal("OnModuleInit was not called on a constructor-built guard")
	}
}

// --- Configuring the app after Init is an error, not a silent no-op.

func TestConfigAfterInitPanics(t *testing.T) {
	app := mustApp(t, Module(ModuleOptions{}))
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	for name, fn := range map[string]func(){
		"UseGlobalGuards": func() { app.UseGlobalGuards(GuardFunc(func(*Ctx) (bool, error) { return false, nil })) },
		"SetGlobalPrefix": func() { app.SetGlobalPrefix("/api") },
		"Use":             func() { app.Use(RequestID()) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s after Init did not panic", name)
				}
			}()
			fn()
		}()
	}
}

// --- Serve must not return before Close has finished running hooks.

type slowShutdown struct{ done *atomic.Bool }

func (s *slowShutdown) OnApplicationShutdown(context.Context, string) error {
	time.Sleep(50 * time.Millisecond)
	s.done.Store(true)
	return nil
}

func TestServeWaitsForCloseHooks(t *testing.T) {
	var done atomic.Bool
	app := mustApp(t, Module(ModuleOptions{Providers: []any{func() *slowShutdown { return &slowShutdown{&done} }}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- app.Serve(ln) }()
	for { // wait until the server is up
		app.mu.Lock()
		up := app.server != nil
		app.mu.Unlock()
		if up {
			break
		}
		time.Sleep(time.Millisecond)
	}
	go app.Close(context.Background())
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if !done.Load() {
		t.Fatal("Serve returned before OnApplicationShutdown finished")
	}
}

// --- A failed Create shuts down the providers it already built.

type closer struct{ closed *atomic.Bool }

func (c *closer) OnApplicationShutdown(context.Context, string) error {
	c.closed.Store(true)
	return nil
}

func TestFailedCreateShutsDownBuiltProviders(t *testing.T) {
	var closed atomic.Bool
	_, err := Create(Module(ModuleOptions{Providers: []any{
		func() *closer { return &closer{&closed} },
		func(*closer) (*DB, error) { return nil, errors.New("boom") },
	}}), quiet...)
	if err == nil {
		t.Fatal("expected Create to fail")
	}
	if !closed.Load() {
		t.Fatal("already-built provider was not shut down")
	}
}

// --- Panics reach route-level filters.

func TestPanicReachesRouteFilters(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/", func(c *Ctx) error { panic("boom") }, Filters(func(c *Ctx, err error) error {
			return c.Text(599, "route filter: "+err.Error())
		}))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	if code, body := call(t, app, "GET", "/", ""); code != 599 || body != "route filter: panic: boom" {
		t.Fatalf("got %d %q", code, body)
	}
}

// --- The response writer keeps Hijacker and ReaderFrom.

func TestResponseWriterExposesOptionalInterfaces(t *testing.T) {
	var hj, rf bool
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/", func(c *Ctx) error {
			_, hj = c.Response().(http.Hijacker)
			_, rf = c.Response().(io.ReaderFrom)
			return c.NoContent(204)
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	call(t, app, "GET", "/", "")
	if !hj || !rf {
		t.Fatalf("Hijacker=%v ReaderFrom=%v", hj, rf)
	}
}

// --- The body limit applies to raw handlers too.

func TestBodyLimitAppliesToRawHandlers(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/raw", func(c *Ctx) error {
			if _, err := io.ReadAll(c.Request.Body); err != nil {
				return err // the default filter turns *http.MaxBytesError into 413
			}
			return c.Text(200, "read all")
		})
		r.Post("/big", func(c *Ctx) error {
			_, err := io.ReadAll(c.Request.Body)
			if err != nil {
				return err
			}
			return c.Text(200, "read all")
		}, BodyLimit(1<<20))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}), WithMaxBodySize(16))
	body := strings.Repeat("x", 100)
	if code, _ := call(t, app, "POST", "/raw", body); code != 413 {
		t.Fatalf("raw handler read past the limit: %d", code)
	}
	if code, _ := call(t, app, "POST", "/big", body); code != 200 {
		t.Fatalf("per-route BodyLimit not applied: %d", code)
	}
}

// --- Invalid UTF-8 in echoed request data must not drop the error response.

type failCodec struct{ stdJSON }

func (failCodec) Encode(io.Writer, any) error { return errors.New("codec down") }

func TestErrorResponseSurvivesBadUTF8AndCodecFailure(t *testing.T) {
	app := mustApp(t, Module(ModuleOptions{}))
	req := httptest.NewRequest("GET", "/", nil)
	req.URL.Path = "/bad\xd7"
	rec := serveReq(app, req)
	if want := `{"statusCode":404,"message":"Cannot GET /bad�","error":"Not Found"}`; rec.Code != 404 || rec.Body.String() != want {
		t.Fatalf("bad UTF-8: got %d %q", rec.Code, rec.Body)
	}

	app = mustApp(t, Module(ModuleOptions{}), WithJSONCodec(failCodec{}))
	rec = serveReq(app, httptest.NewRequest("GET", "/missing", nil))
	if want := `{"statusCode":404,"message":"Not Found","error":"Not Found"}`; rec.Code != 404 || rec.Body.String() != want {
		t.Fatalf("failing codec: got %d %q", rec.Code, rec.Body)
	}
}

// --- A handler that only starts after the middleware returned must not touch
// the (already reused) outer Ctx, and must not run at all.

func TestFromHTTPLateStartIsDropped(t *testing.T) {
	var lateRan atomic.Bool
	started := make(chan struct{})
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/:id", func(c *Ctx) error {
			if c.Param("id") == "late" {
				lateRan.Store(true)
			}
			return c.Text(200, c.Param("id"))
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(FromHTTP(func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/late" {
				h.ServeHTTP(w, r)
				return
			}
			w.WriteHeader(202) // respond now, call next later
			go func() {
				defer close(started)
				time.Sleep(10 * time.Millisecond)
				h.ServeHTTP(httptest.NewRecorder(), r)
			}()
		})
	}))
	if rec := serveReq(app, httptest.NewRequest("GET", "/late", nil)); rec.Code != 202 {
		t.Fatalf("got %d", rec.Code)
	}
	for i := 0; i < 50; i++ { // reuse pooled Ctxs while the late call fires
		if rec := serveReq(app, httptest.NewRequest("GET", "/now", nil)); rec.Body.String() != "now" {
			t.Fatalf("corrupted response %q", rec.Body)
		}
	}
	<-started
	if lateRan.Load() {
		t.Fatal("handler ran after the middleware had already responded")
	}
}
