package nexgo

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// Run longer locally with, e.g.:
//
//	go test -run '^$' -fuzz FuzzRouter -fuzztime 1m
//	go test -run '^$' -fuzz FuzzBind -fuzztime 1m

func FuzzRouter(f *testing.F) {
	var rt router
	for _, p := range []string{
		"/", "/users", "/users/me", "/users/:id", "/users/:id/posts/:post",
		"/files/*path", "/a/b/c/d/e/f/g/h", "/:x/static", "/orgs/:org/*rest",
	} {
		if err := rt.add("GET", p, &route{path: p}); err != nil {
			f.Fatal(err)
		}
	}
	for i := 0; i < 20; i++ { // a wide node, to exercise the map index
		rt.add("GET", "/wide"+strings.Repeat("x", i), &route{path: "wide"})
	}
	for _, seed := range []string{"/", "/users/me", "/users/42/posts/7", "/files/a/b", "//", "/users/%2F", "/wide", "/:x/static"} {
		f.Add(seed, false)
	}
	f.Fuzz(func(t *testing.T, path string, escaped bool) {
		ps := params{escaped: escaped}
		r := rt.find("GET", path, &ps)
		if ps.n < 0 || ps.n > maxParams {
			t.Fatalf("param count %d out of range", ps.n)
		}
		if r == nil {
			if ps.n != 0 {
				t.Fatalf("no match but %d params left behind", ps.n)
			}
			return
		}
		if escaped {
			ps.unescape()
		}
		_ = rt.allowed(path, escaped)
	})
}

type fuzzDTO struct {
	ID     int        `param:"id" validate:"min=1"`
	Page   *uint16    `query:"page"`
	Ratio  float32    `query:"ratio"`
	On     bool       `query:"on"`
	IDs    []int8     `query:"i"`
	Tags   []string   `query:"t" validate:"max=3"`
	When   *time.Time `query:"when"`
	Token  string     `header:"X-Token" validate:"omitempty,len=4"`
	Name   string     `json:"name" validate:"omitempty,min=1,max=20"`
	Email  string     `json:"email" validate:"omitempty,email"`
	Nested *struct {
		N []struct {
			V int `json:"v" validate:"max=10"`
		} `json:"n"`
	} `json:"nested"`
}

func FuzzBind(f *testing.F) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/x/:id", Handle(func(c *Ctx, in fuzzDTO) (fuzzDTO, error) { return in, nil }))
	})
	app := mustApp(f, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}), WithMaxBodySize(1<<12))
	f.Add("1", "page=2&ratio=0.5&on=true&i=1&i=-2&t=a", "abcd", `{"name":"n","nested":{"n":[{"v":1}]}}`, "application/json")
	f.Add("0", "page=99999&when=bad", "", `{`, "")
	f.Add("x", "%zz=1&;", "\x00", `null`, "text/plain")
	f.Fuzz(func(t *testing.T, id, query, token, body, ct string) {
		req := httptest.NewRequest("POST", "/x/1", strings.NewReader(body))
		req.URL.Path = "/x/" + id
		req.URL.RawPath = ""
		req.URL.RawQuery = query
		req.Header.Set("X-Token", token)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		rec := serveReq(app, req)
		switch rec.Code {
		case 201, 400, 404, 413, 415:
		default:
			t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body)
		}
	})
}

// The raw query scanners must agree with net/url wherever they are used.
func FuzzQueryScan(f *testing.F) {
	for _, s := range []string{"a=1&a=2&b=3", "a&a=&=a", "a=1&&a=2", "x=y=z", "a%20b=1&a+b=2", "a=1;a=2"} {
		f.Add(s, "a")
	}
	f.Fuzz(func(t *testing.T, raw, key string) {
		c := &Ctx{Request: httptest.NewRequest("GET", "/", nil)}
		c.Request.URL.RawQuery = raw
		want, _ := url.ParseQuery(raw)
		if got := c.queryAll(key); !slices.Equal(got, want[key]) {
			t.Fatalf("queryAll(%q, %q) = %q, want %q", raw, key, got, want[key])
		}
		c.query = nil
		if got := c.Query(key); got != want.Get(key) {
			t.Fatalf("Query(%q, %q) = %q, want %q", raw, key, got, want.Get(key))
		}
	})
}

// .env values: never panic, and plain values come back unchanged.
func FuzzEnvValue(f *testing.F) {
	for _, s := range []string{`plain`, `a # c`, `"q # k" # c`, `'x'`, `"open`, `a#b`, `""`, `'`, ` # c`, `#c`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, v string) {
		got, err := envValue(v)
		if err == nil && !strings.ContainsAny(v, `#"'`) && got != strings.TrimSpace(v) {
			t.Fatalf("envValue(%q) = %q", v, got)
		}
	})
}
