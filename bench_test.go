package xenon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Benchmarks compare Xenon's full pipeline against a bare net/http ServeMux
// doing the same work. Run: go test -bench . -benchmem

type nopWriter struct{ h http.Header }

func (w *nopWriter) Header() http.Header         { return w.h }
func (w *nopWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *nopWriter) WriteHeader(int)             {}
func (w *nopWriter) reset()                      { clear(w.h) }

type benchUser struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type benchCreate struct {
	Name  string `json:"name" validate:"required,min=2"`
	Email string `json:"email" validate:"required,email"`
}

func benchApp(b testing.TB) *App {
	ctrl := ctrlFunc(func(r *Router) {
		r.Prefix("/api")
		r.Get("/ping", func(c *Ctx) error { return c.Text(200, "pong") })
		r.Get("/users/:id", Handle(func(c *Ctx, in struct {
			ID int `param:"id" validate:"min=1"`
		}) (benchUser, error) {
			return benchUser{ID: in.ID, Name: "ada"}, nil
		}))
		r.Post("/users", Handle(func(c *Ctx, in benchCreate) (benchUser, error) {
			return benchUser{ID: 1, Name: in.Name}, nil
		}))
		// Some extra routes so the tree isn't trivially small.
		for _, p := range []string{"/orgs/:org/repos", "/orgs/:org/members/:user", "/teams", "/teams/:id", "/search", "/static/*path"} {
			r.Get(p, func(c *Ctx) error { return nil })
		}
	})
	app := mustApp(b, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	if err := app.Init(); err != nil {
		b.Fatal(err)
	}
	return app
}

func run(b *testing.B, h http.Handler, req *http.Request, body string) {
	w := &nopWriter{h: http.Header{}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if body != "" {
			req.Body = &stringBody{Reader: strings.NewReader(body)}
		}
		w.reset()
		h.ServeHTTP(w, req)
	}
}

type stringBody struct{ *strings.Reader }

func (stringBody) Close() error { return nil }

func BenchmarkXenon_Static(b *testing.B) {
	run(b, benchApp(b), httptest.NewRequest("GET", "/api/ping", nil), "")
}

func BenchmarkStdMux_Static(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ping", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(200)
		w.Write([]byte("pong"))
	})
	run(b, mux, httptest.NewRequest("GET", "/api/ping", nil), "")
}

func BenchmarkXenon_ParamJSON(b *testing.B) {
	run(b, benchApp(b), httptest.NewRequest("GET", "/api/users/42", nil), "")
}

func BenchmarkStdMux_ParamJSON(b *testing.B) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_ = id
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		stdJSON{}.Encode(w, benchUser{ID: 42, Name: "ada"})
	})
	run(b, mux, httptest.NewRequest("GET", "/api/users/42", nil), "")
}

const createBody = `{"name":"Grace Hopper","email":"grace@example.com"}`

func BenchmarkXenon_BodyValidateJSON(b *testing.B) {
	req := httptest.NewRequest("POST", "/api/users", strings.NewReader(createBody))
	req.Header.Set("Content-Type", "application/json")
	run(b, benchApp(b), req, createBody)
}

func BenchmarkRouter_Find(b *testing.B) {
	app := benchApp(b)
	var ps params
	b.ReportAllocs()
	for b.Loop() {
		ps.n = 0
		if app.router.find("GET", "/api/orgs/golang/members/rsc", &ps) == nil {
			b.Fatal("no match")
		}
	}
}

func (w *nopWriter) WriteString(s string) (int, error) { return len(s), nil }

type benchQuery struct {
	Page  int      `query:"page" validate:"min=1"`
	Limit *int     `query:"limit"`
	Tags  []string `query:"tag"`
	Token string   `header:"X-Token"`
}

func BenchmarkXenon_QueryBind(b *testing.B) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/items", Handle(func(c *Ctx, in benchQuery) (*benchUser, error) {
			return &benchUser{ID: in.Page, Name: "ada"}, nil
		}), Header("Cache-Control", "no-store"))
	})
	app := mustApp(b, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	req := httptest.NewRequest("GET", "/items?page=3&limit=20&tag=a&tag=b", nil)
	req.Header.Set("X-Token", "t")
	run(b, app, req, "")
}

// A wide routing level (300 siblings) exercises the static child index.
func BenchmarkRouter_FindWide(b *testing.B) {
	var rt router
	for i := 0; i < 300; i++ {
		rt.add("GET", "/svc"+strings.Repeat("x", i%7)+string(rune('a'+i%26))+strings.Repeat("y", i/26)+"/v1/:id", &route{})
	}
	path := "/svc" + strings.Repeat("x", 299%7) + string(rune('a'+299%26)) + strings.Repeat("y", 299/26) + "/v1/42"
	var ps params
	b.ReportAllocs()
	for b.Loop() {
		ps.n = 0
		if rt.find("GET", path, &ps) == nil {
			b.Fatal("no match")
		}
	}
}

func BenchmarkXenon_NotFound(b *testing.B) {
	run(b, benchApp(b), httptest.NewRequest("GET", "/api/nope/nothing", nil), "")
}

type benchOrder struct {
	Customer string `json:"customer" validate:"required"`
	Address  struct {
		City string `json:"city" validate:"required"`
	} `json:"address"`
	Items []struct {
		SKU string `json:"sku" validate:"required"`
		Qty int    `json:"qty" validate:"min=1"`
	} `json:"items" validate:"min=1"`
}

const orderBody = `{"customer":"Ada","address":{"city":"Pune"},"items":[` +
	`{"sku":"a","qty":1},{"sku":"b","qty":1},{"sku":"c","qty":1},{"sku":"d","qty":1},{"sku":"e","qty":1},` +
	`{"sku":"f","qty":1},{"sku":"g","qty":1},{"sku":"h","qty":1},{"sku":"i","qty":1},{"sku":"j","qty":1}]}`

// A body with a nested struct and a slice of ten nested structs.
func BenchmarkXenon_NestedBody(b *testing.B) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/orders", Handle(func(c *Ctx, in benchOrder) (int, error) { return len(in.Items), nil }))
	})
	app := mustApp(b, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	req := httptest.NewRequest("POST", "/orders", strings.NewReader(orderBody))
	req.Header.Set("Content-Type", "application/json")
	run(b, app, req, orderBody)
}

// A header tag written in lower case.
func BenchmarkXenon_HeaderLowercase(b *testing.B) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/h", Handle(func(c *Ctx, in struct {
			Token string `header:"x-request-token"`
		}) (string, error) {
			return in.Token, nil
		}))
	})
	app := mustApp(b, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))
	req := httptest.NewRequest("GET", "/h", nil)
	req.Header.Set("X-Request-Token", "t")
	run(b, app, req, "")
}
