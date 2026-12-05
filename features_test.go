package nexgo

import (
	"fmt"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

type optionalIn struct {
	Limit *int       `query:"limit"`
	Since *time.Time `query:"since"`
	IDs   []int      `query:"id"`
	Flags []bool     `query:"flag"`
	Tags  []string   `query:"tag"`
}

type optionalOut struct {
	HasLimit bool     `json:"hasLimit"`
	Limit    int      `json:"limit"`
	Since    string   `json:"since"`
	IDs      []int    `json:"ids"`
	Flags    []bool   `json:"flags"`
	Tags     []string `json:"tags"`
}

type lineItem struct {
	SKU string `json:"sku" validate:"required"`
}

type cartIn struct {
	Items []*lineItem `json:"items"`
}

func TestBindingAndRoutingFeatures(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/opt", Handle(func(c *Ctx, in optionalIn) (optionalOut, error) {
			out := optionalOut{HasLimit: in.Limit != nil, IDs: in.IDs, Flags: in.Flags, Tags: in.Tags}
			if in.Limit != nil {
				out.Limit = *in.Limit
			}
			if in.Since != nil {
				out.Since = in.Since.UTC().Format(time.RFC3339)
			}
			return out, nil
		}))
		r.Post("/cart", Handle(func(c *Ctx, in cartIn) (string, error) { return "ok", nil }))
		r.Get("/files/:name", func(c *Ctx) error { return c.Text(200, c.Param("name")) })
		r.Get("/q", func(c *Ctx) error { return c.Text(200, c.Query("a")+"|"+c.Query("b")) })
		r.Get("/big", Respond(func(c *Ctx) ([]int, error) { return make([]int, 2000), nil }))
		r.Get("/hdr", func(c *Ctx) error { return c.Text(200, "x") }, Header("x-static", "1"))
		r.Post("/only-post", func(c *Ctx) error { return nil })
		r.Get("/serve", func(c *Ctx) error {
			_, err := io.Copy(c.Response(), strings.NewReader("streamed")) // goes through ReadFrom
			return err
		})
	})
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}))

	for _, tc := range []struct{ method, path, body, want string }{
		{"GET", "/opt", "", `200 {"hasLimit":false,"limit":0,"since":"","ids":[],"flags":[],"tags":[]}`},
		{"GET", "/opt?limit=0&since=2026-01-02T03:04:05Z&id=1&id=2&flag=true&tag=x", "",
			`200 {"hasLimit":true,"limit":0,"since":"2026-01-02T03:04:05Z","ids":[1,2],"flags":[true],"tags":["x"]}`},
		{"GET", "/opt?tag=a%20b&tag=c&tag", "",
			`200 {"hasLimit":false,"limit":0,"since":"","ids":[],"flags":[],"tags":["a b","c",""]}`},
		{"GET", "/opt?limit=abc", "", `400 {"statusCode":400,"message":"limit must be a valid int","error":"Bad Request"}`},
		{"GET", "/opt?id=1&id=x", "", `400 {"statusCode":400,"message":"each value in id must be a valid int","error":"Bad Request"}`},
		{"POST", "/cart", `{"items":[{"sku":"a"},null,{"sku":""}]}`,
			`400 {"statusCode":400,"message":["items.2.sku should not be empty"],"error":"Bad Request"}`},
		{"GET", "/files/a%2Fb.txt", "", `200 a/b.txt`},
		{"GET", "/files/plain.txt", "", `200 plain.txt`},
		{"GET", "/q?a=1&b=two", "", `200 1|two`},
		{"GET", "/q?a=x%20y&b=1+2", "", `200 x y|1 2`},
		{"GET", "/q?b=only", "", `200 |only`},
		{"GET", "/serve", "", `200 streamed`},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		if tc.body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := serveReq(app, req)
		if got := fmt.Sprintf("%d %s", rec.Code, strings.TrimSpace(rec.Body.String())); got != tc.want {
			t.Errorf("%s %s\n got: %s\nwant: %s", tc.method, tc.path, got, tc.want)
		}
	}

	// Automatic OPTIONS and a complete Allow header.
	rec := serveReq(app, httptest.NewRequest("OPTIONS", "/hdr", nil))
	if rec.Code != 204 || rec.Header().Get("Allow") != "GET, HEAD, OPTIONS" {
		t.Errorf("OPTIONS: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}
	rec = serveReq(app, httptest.NewRequest("GET", "/only-post", nil))
	if rec.Code != 405 || rec.Header().Get("Allow") != "POST, OPTIONS" {
		t.Errorf("405: %d Allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	// Large JSON bodies carry a Content-Length (no chunked encoding).
	rec = serveReq(app, httptest.NewRequest("GET", "/big", nil))
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(rec.Body.Len()) {
		t.Errorf("Content-Length %q for %d-byte body", cl, rec.Body.Len())
	}

	// Static headers are canonicalized.
	rec = serveReq(app, httptest.NewRequest("GET", "/hdr", nil))
	if rec.Header().Get("X-Static") != "1" {
		t.Errorf("static header missing: %v", rec.Header())
	}
}

func TestWideRouterUsesIndex(t *testing.T) {
	var rt router
	for i := 0; i < 200; i++ {
		if err := rt.add("GET", fmt.Sprintf("/r%d/x", i), &route{path: strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
	}
	rt.add("GET", "/:id/x", &route{path: "param"})
	var ps params
	for _, tc := range []struct{ path, want string }{{"/r0/x", "0"}, {"/r199/x", "199"}, {"/zzz/x", "param"}} {
		ps.n = 0
		if r := rt.find("GET", tc.path, &ps); r == nil || r.path != tc.want {
			t.Errorf("%s: got %v want %s", tc.path, r, tc.want)
		}
	}
}
