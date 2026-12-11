package nexgo

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"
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

// =====================================================================
// Regression tests for the second review (post-v0.1.0 main).

// --- Errors from behind FromHTTP(http.TimeoutHandler) still reach the filters.

func timeoutMW() Middleware {
	return FromHTTP(func(h http.Handler) http.Handler { return http.TimeoutHandler(h, time.Second, "timeout") })
}

func TestFromHTTPTimeoutKeepsErrorResponses(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/only-get", func(c *Ctx) error { return c.Text(200, "ok") })
		r.Get("/missing", func(c *Ctx) error { return NotFound("no such thing") }, Middlewares(timeoutMW()))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(timeoutMW())
	for _, tc := range []struct{ method, path, want string }{
		{"GET", "/nope", `404 {"statusCode":404,"message":"Cannot GET /nope","error":"Not Found"}`},
		{"POST", "/only-get", `405 {"statusCode":405,"message":"Method Not Allowed","error":"Method Not Allowed"}`},
		{"GET", "/missing", `404 {"statusCode":404,"message":"no such thing","error":"Not Found"}`},
		{"GET", "/only-get", `200 ok`},
	} {
		code, body := call(t, app, tc.method, tc.path, "")
		if got := strconv.Itoa(code) + " " + body; got != tc.want {
			t.Errorf("%s %s: got %s, want %s", tc.method, tc.path, got, tc.want)
		}
	}
}

// --- Streaming and upgrades work behind any FromHTTP middleware.

func TestFromHTTPKeepsFlushAndHijack(t *testing.T) {
	passThrough := FromHTTP(func(h http.Handler) http.Handler { return h })
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/stream", func(c *Ctx) error {
			c.Response().Write([]byte("data: 1\n\n"))
			return http.NewResponseController(c.Response()).Flush()
		})
		r.Get("/upgrade", func(c *Ctx) error {
			conn, buf, err := http.NewResponseController(c.Response()).Hijack()
			if err != nil {
				return err
			}
			defer conn.Close()
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 8\r\nConnection: close\r\n\r\nhijacked")
			return buf.Flush()
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(passThrough)

	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, httptest.NewRequest("GET", "/stream", nil))
	if !rec.Flushed || rec.Body.String() != "data: 1\n\n" {
		t.Fatalf("flush: flushed=%v body=%q", rec.Flushed, rec.Body)
	}

	srv := httptest.NewServer(app)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/upgrade")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "hijacked" {
		t.Fatalf("hijack: %d %q", res.StatusCode, body)
	}
}

// --- Middleware outside a FromHTTP layer still sees the route and response.

func TestFromHTTPCopiesRouteBack(t *testing.T) {
	var gotPath, gotID string
	var gotSize int64
	var gotStatus int
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/users/:id", func(c *Ctx) error { return c.Text(201, "hello") })
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			err := next(c)
			gotPath, gotID, gotSize, gotStatus = c.RoutePath(), c.Param("id"), c.rw.size, c.StatusCode()
			return err
		}
	}, FromHTTP(func(h http.Handler) http.Handler { return h }))
	call(t, app, "GET", "/users/7", "")
	if gotPath != "/users/:id" || gotID != "7" || gotSize != 5 || gotStatus != 201 {
		t.Fatalf("outer middleware saw path=%q id=%q size=%d status=%d", gotPath, gotID, gotSize, gotStatus)
	}
}

// --- Serve returns (after shutdown hooks) when the server is closed directly.

func TestServeReturnsWhenServerClosedExternally(t *testing.T) {
	var done atomic.Bool
	srvCh := make(chan *http.Server, 1)
	app := mustApp(t, Module(ModuleOptions{Providers: []any{func() *slowShutdown { return &slowShutdown{&done} }}}),
		WithServer(func(s *http.Server) { srvCh <- s }))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- app.Serve(ln) }()
	srv := <-srvCh
	for { // wait until Serve is accepting
		if c, err := net.Dial("tcp", ln.Addr().String()); err == nil {
			c.Close()
			break
		}
		time.Sleep(time.Millisecond)
	}
	srv.Close()
	select {
	case <-served:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve still blocked after the server was closed")
	}
	if !done.Load() {
		t.Fatal("shutdown hooks did not run")
	}
}

// --- Misconfigured inputs fail at startup instead of at request time.

type badDefaultIn struct {
	Page int `query:"page" default:"abc"`
}
type wrongParamIn struct {
	OrgID string `param:"orgId"`
}
type nestedSourceIn struct {
	Filter struct {
		Status string `query:"status"`
	}
}
type sliceDefaultIn struct {
	Tags []string `query:"tag" default:"a,b"`
	IDs  []int    `query:"id" default:"1, 2"`
}

func TestInputMisconfigurationFailsAtInit(t *testing.T) {
	for name, tc := range map[string]struct {
		path    string
		handler any
		want    string
	}{
		"bad default":   {"/x", Handle(func(c *Ctx, in badDefaultIn) (string, error) { return "", nil }), `default "abc" for page is not a valid int`},
		"wrong param":   {"/orgs/:id", Handle(func(c *Ctx, in wrongParamIn) (string, error) { return "", nil }), `param:"orgId" but the path has no :orgId (it has :id)`},
		"nested source": {"/x", Handle(func(c *Ctx, in nestedSourceIn) (string, error) { return "", nil }), `nexgo.nestedSourceIn.Filter: nested struct has query/param/header tags`},
	} {
		t.Run(name, func(t *testing.T) {
			ctrl := ctrlFunc(func(r *Router) { r.Get(tc.path, tc.handler) })
			app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
			if err := app.Init(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error containing %q", err, tc.want)
			}
		})
	}

	// Slice defaults are comma-separated lists.
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/s", Handle(func(c *Ctx, in sliceDefaultIn) (sliceDefaultIn, error) { return in, nil }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	if code, body := call(t, app, "GET", "/s", ""); code != 200 || body != `{"Tags":["a","b"],"IDs":[1,2]}` {
		t.Fatalf("slice defaults: %d %s", code, body)
	}
	if code, body := call(t, app, "GET", "/s?tag=z", ""); code != 200 || body != `{"Tags":["z"],"IDs":[1,2]}` {
		t.Fatalf("slice override: %d %s", code, body)
	}
}

// --- Config defaults are checked when the config is loaded.

func TestConfigBadDefaultIsAProgrammingError(t *testing.T) {
	type cfg struct {
		Port int `env:"PORT" default:"http"`
	}
	_, err := LoadConfig[cfg](ConfigLookup(func(string) (string, bool) { return "", false }))
	var ce *ConfigError
	if err == nil || errors.As(err, &ce) || !strings.Contains(err.Error(), `default "http" for PORT is not a valid int`) {
		t.Fatalf("got %v", err)
	}
}

// --- .env inline comments.

func TestEnvFileInlineComments(t *testing.T) {
	path := t.TempDir() + "/.env"
	os.WriteFile(path, []byte("A=one # note\nB=\"two # kept\" # note\nC='three'\nD=four#notacomment\n"), 0o600)
	vals, err := readEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if vals["A"] != "one" || vals["B"] != "two # kept" || vals["C"] != "three" || vals["D"] != "four#notacomment" {
		t.Fatalf("%q", vals)
	}
}

// --- OpenAPI edge cases.

type Status string

func TestOpenAPIEdgeCases(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/items:batch", func(c *Ctx) error { return nil })
		r.Get("/files/*", Handle(func(c *Ctx, in struct {
			Path string `param:"*"`
		}) (string, error) {
			return in.Path, nil
		}))
		r.Get("/status", Respond(func(c *Ctx) (Status, error) { return "ok", nil }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	raw, err := app.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	checkSpec(t, raw)
	var doc oaDoc
	json.Unmarshal(raw, &doc)
	if op := doc.Paths["/items:batch"]; op == nil || op.Post == nil || len(op.Post.Parameters) != 0 {
		t.Errorf("/items:batch documented as %v", keys(doc.Paths))
	}
	if op := doc.Paths["/files/{wildcard}"].Get; len(op.Parameters) != 1 || op.Parameters[0].Name != "wildcard" {
		t.Errorf("wildcard params: %+v", op.Parameters)
	}
	if _, ok := doc.Paths["/status"].Get.Responses["200"].Content["application/json"]; !ok {
		t.Errorf("named string result: %+v", doc.Paths["/status"].Get.Responses["200"])
	}
	if code, body := call(t, app, "GET", "/status", ""); code != 200 || body != `"ok"` {
		t.Errorf("named string served as %d %s", code, body)
	}
}

// --- app.OpenAPI() from a bootstrap hook must not deadlock.

type specOnBoot struct {
	app  **App
	spec []byte
}

func (s *specOnBoot) OnApplicationBootstrap(context.Context) error {
	var err error
	s.spec, err = (*s.app).OpenAPI()
	return err
}

func TestOpenAPIFromBootstrapHook(t *testing.T) {
	var app *App
	hook := &specOnBoot{app: &app}
	ctrl := ctrlFunc(func(r *Router) { r.Get("/x", func(c *Ctx) error { return nil }) })
	app = mustApp(t, Module(ModuleOptions{Providers: []any{Value(hook)}, Controllers: []any{func() ctrlFunc { return ctrl }}}))
	done := make(chan error, 1)
	go func() { done <- app.Init() }()
	select {
	case err := <-done:
		if err != nil || !strings.Contains(string(hook.spec), `"/x"`) {
			t.Fatalf("err=%v spec=%s", err, hook.spec)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("app.OpenAPI() inside OnApplicationBootstrap deadlocked")
	}
}

// --- Spec and docs routes go through global guards like every other route.

func TestOpenAPIRoutesUseGlobalGuards(t *testing.T) {
	app := mustApp(t, Module(ModuleOptions{}), WithOpenAPI(OpenAPIOptions{}))
	app.UseGlobalGuards(GuardFunc(func(c *Ctx) (bool, error) { return c.Header("X-Key") == "k", nil }))
	if code, _ := call(t, app, "GET", "/openapi.json", ""); code != 403 {
		t.Fatalf("unguarded spec: %d", code)
	}
	req := httptest.NewRequest("GET", "/docs", nil)
	req.Header.Set("X-Key", "k")
	if rec := serveReq(app, req); rec.Code != 200 {
		t.Fatalf("guarded docs with key: %d", rec.Code)
	}
}

// --- Embedded structs of unexported types are walked like exported ones:
// their query fields bind, their rules run, their config fields load.

type embPaging struct {
	Page int `query:"page" default:"1" validate:"max=100"`
}

type embAudit struct {
	Reason string `json:"reason" validate:"required,min=5"`
}

type embCfg struct {
	Port int `env:"PORT" default:"3000"`
}

func TestUnexportedEmbeddedStructs(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/list", Handle(func(c *Ctx, in struct{ embPaging }) (string, error) {
			return strconv.Itoa(in.Page), nil
		}))
		r.Post("/notes", Handle(func(c *Ctx, in struct {
			embAudit
			Name string `json:"name" validate:"required"`
		}) (string, error) {
			return in.Name + ":" + in.Reason, nil
		}))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/list", "", 200, "1"},
		{"GET", "/list?page=7", "", 200, "7"},
		{"GET", "/list?page=700", "", 400, "page must not be greater than 100"},
		{"POST", "/notes", `{"name":"a"}`, 400, "reason should not be empty"},
		{"POST", "/notes", `{"name":"a","reason":"x"}`, 400, "reason must be longer than or equal to 5"},
		{"POST", "/notes", `{"name":"a","reason":"because"}`, 201, "a:because"},
	} {
		code, body := call(t, app, tc.method, tc.path, tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s %s: %d %s, want %d containing %q", tc.method, tc.path, tc.body, code, body, tc.code, tc.want)
		}
	}
	spec, err := app.OpenAPI()
	if err != nil || !strings.Contains(string(spec), `"name":"page"`) {
		t.Errorf("query param from unexported embed not documented: %v", err)
	}

	ptrCtrl := ctrlFunc(func(r *Router) {
		r.Get("/p", Handle(func(c *Ctx, in struct{ *embPaging }) (string, error) { return "", nil }))
	})
	if err := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ptrCtrl }}})).Init(); err == nil ||
		!strings.Contains(err.Error(), "embed the struct by value") {
		t.Errorf("embedded pointer with query tags: %v", err)
	}

	cfg, err := LoadConfig[struct{ embCfg }](ConfigLookup(func(string) (string, bool) { return "", false }))
	if err != nil || cfg.Port != 3000 {
		t.Fatalf("config default: %+v %v", cfg, err)
	}
	cfg, err = LoadConfig[struct{ embCfg }](ConfigLookup(func(string) (string, bool) { return "8080", true }))
	if err != nil || cfg.Port != 8080 {
		t.Fatalf("config env: %+v %v", cfg, err)
	}
}

// --- Serve after Close refuses to start instead of serving a torn-down app.

func TestServeAfterCloseReturnsServerClosed(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) { r.Get("/x", func(c *Ctx) error { return c.Text(200, "alive") }) })
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	if err := app.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(ln) }()
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			t.Fatalf("Serve after Close = %v, want http.ErrServerClosed", err)
		}
	case <-time.After(2 * time.Second):
		ln.Close()
		t.Fatal("Serve after Close is serving")
	}
	if _, err := net.Dial("tcp", ln.Addr().String()); err == nil {
		t.Fatal("Serve left the listener open")
	}
}

// --- An empty .env value followed by a comment is empty.

func TestEnvFileEmptyValueWithComment(t *testing.T) {
	path := t.TempDir() + "/.env"
	os.WriteFile(path, []byte("B= # only a comment\nT=\t# tab\nC=#fff\nE=\n"), 0o600)
	vals, err := readEnvFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if vals["B"] != "" || vals["T"] != "" || vals["C"] != "#fff" || vals["E"] != "" {
		t.Fatalf("%q", vals)
	}
}

// --- Validating nested DTOs and slices of them allocates nothing when the
// input is valid.

type allocOrder struct {
	Name    string `json:"name" validate:"required"`
	Address struct {
		City string `json:"city" validate:"required"`
	} `json:"address"`
	Contact *struct {
		Email string `json:"email" validate:"email"`
	} `json:"contact"`
	Items []struct {
		SKU string `json:"sku" validate:"required"`
		Qty int    `json:"qty" validate:"min=1"`
	} `json:"items"`
	Refs []*struct {
		ID string `json:"id" validate:"required"`
	} `json:"refs"`
}

func TestNestedValidationDoesNotAllocate(t *testing.T) {
	sv, err := compileValidator(reflect.TypeFor[allocOrder]())
	if err != nil {
		t.Fatal(err)
	}
	var o allocOrder
	if err := json.Unmarshal([]byte(`{"name":"x","address":{"city":"Pune"},"contact":{"email":"a@b.co"},
		"items":[{"sku":"a","qty":1},{"sku":"b","qty":2},{"sku":"c","qty":3}],"refs":[{"id":"r"},null]}`), &o); err != nil {
		t.Fatal(err)
	}
	if errs := sv.validate(unsafe.Pointer(&o), nil); len(errs) > 0 {
		t.Fatal(errs)
	}
	if n := testing.AllocsPerRun(100, func() { sv.validate(unsafe.Pointer(&o), nil) }); n != 0 {
		t.Fatalf("valid input: %v allocs, want 0", n)
	}
	// Failures still name the full path.
	o.Items[1].Qty, o.Refs[0].ID, o.Contact.Email = 0, "", "bad"
	got := strings.Join((&ValidationError{Errors: sv.validate(unsafe.Pointer(&o), nil)}).Messages(), "; ")
	want := "contact.email must be an email; items.1.qty must not be less than 1; refs.0.id should not be empty"
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// --- A header tag in any case costs no more than its canonical form.

func TestHeaderTagCaseDoesNotAllocate(t *testing.T) {
	allocs := func(h any) float64 {
		ctrl := ctrlFunc(func(r *Router) { r.Get("/h", h) })
		app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
		req := httptest.NewRequest("GET", "/h", nil)
		req.Header.Set("X-Request-Token", "tok")
		if rec := serveReq(app, req); rec.Body.String() != "tok" {
			t.Fatalf("got %q", rec.Body)
		}
		w := &nopWriter{h: http.Header{}}
		return testing.AllocsPerRun(200, func() { w.reset(); app.ServeHTTP(w, req) })
	}
	canonical := allocs(Handle(func(c *Ctx, in struct {
		T string `header:"X-Request-Token"`
	}) (string, error) {
		return in.T, nil
	}))
	lower := allocs(Handle(func(c *Ctx, in struct {
		T string `header:"x-request-token"`
	}) (string, error) {
		return in.T, nil
	}))
	if lower > canonical {
		t.Fatalf("lowercase header tag: %v allocs, canonical: %v", lower, canonical)
	}
}

// --- Minor: *string results are documented as JSON; outer middleware sees
// 101 after a hijack behind FromHTTP; a default that breaks its own rule is
// a startup error.

func TestPointerStringResultDocumentedAsJSON(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/ptr", Respond(func(c *Ctx) (*string, error) { s := "up"; return &s, nil }))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	rec := serveReq(app, httptest.NewRequest("GET", "/ptr", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Fatalf("sent as %q", ct)
	}
	spec, _ := app.OpenAPI()
	if strings.Contains(string(spec), "text/plain") || !strings.Contains(string(spec), "application/json") {
		t.Fatalf("%s", spec)
	}
}

func TestHijackStatusVisibleOutsideFromHTTP(t *testing.T) {
	status := make(chan int, 1)
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/upgrade", func(c *Ctx) error {
			conn, buf, err := http.NewResponseController(c.Response()).Hijack()
			if err != nil {
				return err
			}
			defer conn.Close()
			buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
			return buf.Flush()
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	app.Use(Middleware(func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			err := next(c)
			status <- c.StatusCode()
			return err
		}
	}), FromHTTP(func(h http.Handler) http.Handler { return h }))
	srv := httptest.NewServer(app)
	defer srv.Close()
	res, err := http.Get(srv.URL + "/upgrade")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := <-status; got != http.StatusSwitchingProtocols {
		t.Fatalf("outer middleware saw status %d, want 101", got)
	}
}

func TestDefaultBreakingItsOwnRuleFailsAtInit(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/d", Handle(func(c *Ctx, in struct {
			Page int `query:"page" default:"0" validate:"min=1"`
		}) (string, error) {
			return "", nil
		}))
	})
	app, err := Create(Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}), quiet...)
	if err == nil {
		err = app.Init()
	}
	if err == nil || !strings.Contains(err.Error(), `default "0"`) || !strings.Contains(err.Error(), "min=1") {
		t.Fatalf("got %v", err)
	}
	_, err = LoadConfig[struct {
		Port int `env:"PORT" default:"0" validate:"min=1"`
	}](ConfigLookup(func(string) (string, bool) { return "", false }))
	if err == nil || !strings.Contains(err.Error(), `default "0"`) {
		t.Fatalf("config: got %v", err)
	}
	// With omitempty, a zero default skips the rules, so it is fine.
	cfg, err := LoadConfig[struct {
		Port int `env:"PORT" default:"0" validate:"omitempty,min=1"`
	}](ConfigLookup(func(string) (string, bool) { return "", false }))
	if err != nil || cfg.Port != 0 {
		t.Fatalf("omitempty config: %v", err)
	}
	ctrl = ctrlFunc(func(r *Router) {
		r.Get("/d", Handle(func(c *Ctx, in struct {
			Page int `query:"page" default:"0" validate:"min=1,omitempty"`
		}) (string, error) {
			return "", nil
		}))
	})
	if err := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}})).Init(); err != nil {
		t.Fatalf("omitempty input: %v", err)
	}
}

// --- Shutdown is bounded by its timeout even if a hook ignores its context,
// and after the first signal a second one gets the default behaviour.

type stuckHook struct{ release chan struct{} }

func (h *stuckHook) OnApplicationShutdown(context.Context, string) error {
	<-h.release // ignores its context
	return nil
}

func TestShutdownIsBoundedAndSecondSignalKills(t *testing.T) {
	hook := &stuckHook{release: make(chan struct{})}
	defer close(hook.release)
	mod := Module(ModuleOptions{Providers: []any{Value(hook)}})

	// Close returns once its context is done.
	app := mustApp(t, mod)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := app.Close(ctx)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > time.Second {
		t.Fatalf("Close with a stuck hook: %v after %v", err, time.Since(start))
	}

	// Serve: the first signal starts shutdown and unregisters the handler; Serve
	// returns after the shutdown timeout.
	sigs := make(chan chan<- os.Signal, 1)
	stopped := make(chan struct{})
	oldNotify, oldStop := notifySignals, stopSignals
	notifySignals = func(c chan<- os.Signal) { sigs <- c }
	stopSignals = func(chan<- os.Signal) {
		select {
		case <-stopped:
		default:
			close(stopped)
		}
	}
	defer func() { notifySignals, stopSignals = oldNotify, oldStop }()

	app = mustApp(t, mod, WithShutdownTimeout(300*time.Millisecond))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(ln) }()
	(<-sigs) <- os.Interrupt
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("signal handler still registered after the first signal")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Serve returned %v, want a deadline error", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve still blocked by a stuck shutdown hook")
	}
}

// --- Value rules apply to the pointed-to value of pointer fields.

func TestPointerFieldsTakeValueRules(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/items", Handle(func(c *Ctx, in struct {
			Limit *int `query:"limit" validate:"omitempty,min=1,max=50"`
		}) (string, error) {
			if in.Limit == nil {
				return "none", nil
			}
			return strconv.Itoa(*in.Limit), nil
		}))
		r.Patch("/users", Handle(func(c *Ctx, in struct {
			Email *string `json:"email" validate:"omitempty,email"`
			Name  *string `json:"name" validate:"min=2"`
		}) (string, error) {
			return "ok", nil
		}))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	for _, tc := range []struct {
		method, path, body string
		code               int
		want               string
	}{
		{"GET", "/items", "", 200, "none"},
		{"GET", "/items?limit=10", "", 200, "10"},
		{"GET", "/items?limit=0", "", 400, "limit must not be less than 1"},
		{"GET", "/items?limit=99", "", 400, "limit must not be greater than 50"},
		{"PATCH", "/users", `{}`, 200, "ok"},
		{"PATCH", "/users", `{"email":"a@b.co","name":"Al"}`, 200, "ok"},
		{"PATCH", "/users", `{"email":"nope"}`, 400, "email must be an email"},
		{"PATCH", "/users", `{"name":"A"}`, 400, "name must be longer than or equal to 2"},
	} {
		code, body := call(t, app, tc.method, tc.path, tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s %s %s: %d %s, want %d containing %q", tc.method, tc.path, tc.body, code, body, tc.code, tc.want)
		}
	}
}

// --- Tags on unexported fields, and *struct config sections, are startup
// errors instead of being ignored.

func TestIgnoredTagsAreStartupErrors(t *testing.T) {
	initErr := func(h any) error {
		ctrl := ctrlFunc(func(r *Router) { r.Get("/x", h) })
		return mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}})).Init()
	}
	for name, h := range map[string]any{
		"query": Handle(func(c *Ctx, in struct {
			page int `query:"page"`
		}) (string, error) {
			return strconv.Itoa(in.page), nil
		}),
		"validate": Handle(func(c *Ctx, in struct {
			Name string `json:"name"`
			note string `validate:"required"`
		}) (string, error) {
			return in.note, nil
		}),
	} {
		if err := initErr(h); err == nil || !strings.Contains(err.Error(), "unexported") {
			t.Errorf("%s tag on an unexported field: %v", name, err)
		}
	}

	none := ConfigLookup(func(string) (string, bool) { return "", false })
	if _, err := LoadConfig[struct {
		port int `env:"PORT" validate:"required"`
	}](none); err == nil || !strings.Contains(err.Error(), "unexported") {
		t.Errorf("env tag on an unexported field: %v", err)
	}
	type dbConfig struct {
		Host string `env:"HOST" validate:"required"`
	}
	if _, err := LoadConfig[struct {
		DB *dbConfig `envPrefix:"DB_"`
	}](none); err == nil || !strings.Contains(err.Error(), "DB") {
		t.Errorf("*struct config section: %v", err)
	}
	if _, err := LoadConfig[struct {
		db dbConfig `envPrefix:"DB_"`
	}](none); err == nil || !strings.Contains(err.Error(), "unexported") {
		t.Errorf("unexported config section: %v", err)
	}
	// A *struct without env tags is left alone, as other untagged fields are.
	if _, err := LoadConfig[struct {
		Logger *http.Client
	}](none); err != nil {
		t.Errorf("untagged *struct: %v", err)
	}
}

// --- Media types are matched case-insensitively.

func TestJSONContentTypeIsCaseInsensitive(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/x", Handle(func(c *Ctx, in struct {
			Name string `json:"name"`
		}) (string, error) {
			return in.Name, nil
		}))
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	for _, ct := range []string{"Application/JSON", "APPLICATION/JSON;charset=UTF-8", "application/vnd.api+JSON"} {
		req := httptest.NewRequest("POST", "/x", strings.NewReader(`{"name":"ok"}`))
		req.Header.Set("Content-Type", ct)
		if rec := serveReq(app, req); rec.Code != 201 || rec.Body.String() != "ok" {
			t.Errorf("%s: %d %s", ct, rec.Code, rec.Body)
		}
	}
}

// --- Two imports exporting different providers for the same token is an
// error, not a silent pick by import order. The same provider re-exported
// through two paths is fine.

type Salute interface{ Hail() string }
type saluteA struct{}
type saluteB struct{}

func (saluteA) Hail() string { return "a" }
func (saluteB) Hail() string { return "b" }

type needsSalute struct{ g Salute }

func TestAmbiguousImportsAreAnError(t *testing.T) {
	a := Module(ModuleOptions{Name: "A", Providers: []any{Provide[Salute](saluteA{})}, Exports: []any{Token[Salute]()}})
	b := Module(ModuleOptions{Name: "B", Providers: []any{Provide[Salute](saluteB{})}, Exports: []any{Token[Salute]()}})
	root := Module(ModuleOptions{
		Name:      "Root",
		Imports:   []*ModuleDef{a, b},
		Providers: []any{func(g Salute) *needsSalute { return &needsSalute{g} }},
	})
	_, err := Create(root, quiet...)
	if err == nil || !strings.Contains(err.Error(), "A") || !strings.Contains(err.Error(), "B") {
		t.Fatalf("got %v", err)
	}

	reexport := Module(ModuleOptions{Name: "Re", Imports: []*ModuleDef{a}, Exports: []any{a}})
	root = Module(ModuleOptions{
		Imports:   []*ModuleDef{a, reexport},
		Providers: []any{func(g Salute) *needsSalute { return &needsSalute{g} }},
	})
	if _, err := Create(root, quiet...); err != nil {
		t.Fatalf("same provider through two imports: %v", err)
	}
}

// --- Close after a finished shutdown reports its result, even with a done
// context.

func TestCloseAfterShutdownIgnoresDoneContext(t *testing.T) {
	app := mustApp(t, Module(ModuleOptions{}))
	if err := app.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 200; i++ {
		if err := app.Close(ctx); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
}

// --- When shutdown times out, the server stops anyway.

type stuckDestroy struct{ release chan struct{} }

func (h *stuckDestroy) OnModuleDestroy(context.Context) error {
	<-h.release
	return nil
}

func TestShutdownTimeoutStopsServer(t *testing.T) {
	hook := &stuckDestroy{release: make(chan struct{})}
	defer close(hook.release)
	ctrl := ctrlFunc(func(r *Router) { r.Get("/x", func(c *Ctx) error { return c.Text(200, "alive") }) })
	app := mustApp(t, Module(ModuleOptions{Providers: []any{Value(hook)}, Controllers: []any{func() ctrlFunc { return ctrl }}}),
		WithShutdownTimeout(300*time.Millisecond))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- app.Serve(ln) }()
	url := "http://" + ln.Addr().String() + "/x"
	waitUp(t, url)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := app.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v", err)
	}
	if res, err := (&http.Client{Timeout: time.Second}).Get(url); err == nil {
		res.Body.Close()
		t.Fatalf("still serving after the shutdown timed out: %d", res.StatusCode)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func waitUp(t *testing.T, url string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if res, err := http.Get(url); err == nil {
			res.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("server did not start")
}

// --- A shutdown timeout names what it was waiting for.

func TestShutdownTimeoutNamesInFlightRequests(t *testing.T) {
	started := make(chan struct{})
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/slow", func(c *Ctx) error {
			close(started)
			time.Sleep(600 * time.Millisecond)
			return c.Text(200, "done")
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- app.Serve(ln) }()
	defer func() { <-served }() // don't leave Serve running into other tests
	go http.Get("http://" + ln.Addr().String() + "/slow")
	<-started

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	err = app.Close(ctx)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "in-flight requests") || strings.Contains(err.Error(), "hook") {
		t.Fatalf("got %v", err)
	}
}

// --- The same ConfigModule written inline twice gets an error that says
// how to fix it.

type twiceConfig struct {
	Port int `env:"PORT" default:"3000"`
}

func TestDuplicateModuleInstancesGetAHint(t *testing.T) {
	a := Module(ModuleOptions{Name: "A", Imports: []*ModuleDef{ConfigModule[twiceConfig]()}})
	b := Module(ModuleOptions{Name: "B", Imports: []*ModuleDef{ConfigModule[twiceConfig]()}})
	// The root sees both copies as global modules.
	_, err := Create(Module(ModuleOptions{Imports: []*ModuleDef{a, b},
		Providers: []any{func(c *twiceConfig) *needsSalute { return nil }}}), quiet...)
	if err == nil || !strings.Contains(err.Error(), "variable") {
		t.Fatalf("got %v", err)
	}
}

// --- Config sections in slices or maps are startup errors, like pointer
// sections.

func TestConfigSectionsInCollectionsAreErrors(t *testing.T) {
	type section struct {
		Host string `env:"HOST" validate:"required"`
	}
	none := ConfigLookup(func(string) (string, bool) { return "", false })
	if _, err := LoadConfig[struct{ Servers []section }](none); err == nil || !strings.Contains(err.Error(), "Servers") {
		t.Errorf("slice section: %v", err)
	}
	if _, err := LoadConfig[struct{ Servers map[string]section }](none); err == nil || !strings.Contains(err.Error(), "Servers") {
		t.Errorf("map section: %v", err)
	}
	if _, err := LoadConfig[struct{ Servers [2]section }](none); err == nil || !strings.Contains(err.Error(), "Servers") {
		t.Errorf("array section: %v", err)
	}
}

// --- A panicking shutdown hook becomes an error: the process survives, and
// the other hooks and the server shutdown still run.

type panicDestroy struct{}

func (panicDestroy) OnModuleDestroy(context.Context) error { panic("destroy exploded") }

type recordShutdown struct{ called atomic.Bool }

func (r *recordShutdown) OnApplicationShutdown(context.Context, string) error {
	r.called.Store(true)
	return nil
}

func TestPanickingShutdownHookIsAnError(t *testing.T) {
	rec := &recordShutdown{}
	app := mustApp(t, Module(ModuleOptions{Providers: []any{Value(panicDestroy{}), Value(rec)}}))
	err := app.Close(context.Background())
	if err == nil || !strings.Contains(err.Error(), "panicked") || !strings.Contains(err.Error(), "destroy exploded") {
		t.Fatalf("got %v", err)
	}
	if !rec.called.Load() {
		t.Fatal("later hooks were skipped")
	}
}

// --- A later Close with a shorter context stops waiting but doesn't cut
// short the shutdown started by the first caller.

func TestLaterCloseDoesNotForceShutdown(t *testing.T) {
	started := make(chan struct{})
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/slow", func(c *Ctx) error {
			close(started)
			time.Sleep(500 * time.Millisecond)
			return c.Text(200, "done")
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() { served <- app.Serve(ln) }()
	defer func() { <-served }()
	got := make(chan string, 1)
	go func() {
		res, err := http.Get("http://" + ln.Addr().String() + "/slow")
		if err != nil {
			got <- err.Error()
			return
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		got <- string(b)
	}()
	<-started

	first := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		first <- app.Close(ctx)
	}()
	time.Sleep(50 * time.Millisecond) // let the first Close start the shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := app.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second Close = %v", err)
	}
	if body := <-got; body != "done" {
		t.Fatalf("in-flight request was cut: %s", body)
	}
	if err := <-first; err != nil {
		t.Fatalf("first Close = %v", err)
	}
}
