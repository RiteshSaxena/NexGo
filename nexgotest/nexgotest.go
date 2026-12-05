// Package nexgotest provides fluent HTTP assertions for testing NexGo
// applications, or any http.Handler, without a network:
//
//	func TestUsers(t *testing.T) {
//		api := nexgotest.New(t, nexgotest.App(t, AppModule))
//
//		api.Get("/users/1").
//			ExpectStatus(200).
//			ExpectJSON(`{"id":1,"name":"Ada"}`)
//
//		var created User
//		api.Post("/users", map[string]any{"name": "Grace"}).
//			Bearer("admin-token").
//			ExpectStatus(201).
//			Decode(&created)
//	}
//
// A request is sent on its first Expect or read call. Failed expectations
// are reported with t.Errorf, so one test shows every mismatch, and include
// the method, path and response body.
package nexgotest

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/riteshsaxena/nexgo"
)

// App creates root with a silent logger, runs Init, and closes the app when
// the test ends. Fatal on any error. Pass nexgo.Override options to replace
// dependencies.
func App(t testing.TB, root *nexgo.ModuleDef, opts ...nexgo.Option) *nexgo.App {
	t.Helper()
	opts = append([]nexgo.Option{nexgo.WithLogger(slog.New(slog.DiscardHandler)), nexgo.WithQuietRoutes()}, opts...)
	app, err := nexgo.Create(root, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	return app
}

// Client sends requests to a handler.
type Client struct {
	t       testing.TB
	h       http.Handler
	headers http.Header
}

// New returns a client for h. If h is a *nexgo.App that is not initialized
// yet, New initializes it and fails the test on error.
func New(t testing.TB, h http.Handler) *Client {
	t.Helper()
	if app, ok := h.(*nexgo.App); ok {
		if err := app.Init(); err != nil {
			t.Fatal(err)
		}
	}
	return &Client{t: t, h: h, headers: http.Header{}}
}

// WithHeader returns a copy of the client that sends the header on every
// request.
func (c *Client) WithHeader(name, value string) *Client {
	cp := *c
	cp.headers = c.headers.Clone()
	cp.headers.Set(name, value)
	return &cp
}

// WithBearer returns a copy of the client that sends "Authorization: Bearer
// token" on every request.
func (c *Client) WithBearer(token string) *Client {
	return c.WithHeader("Authorization", "Bearer "+token)
}

// Get starts a GET request.
func (c *Client) Get(path string) *Request { return c.Request(http.MethodGet, path, nil) }

// Delete starts a DELETE request.
func (c *Client) Delete(path string) *Request { return c.Request(http.MethodDelete, path, nil) }

// Head starts a HEAD request.
func (c *Client) Head(path string) *Request { return c.Request(http.MethodHead, path, nil) }

// Options starts an OPTIONS request.
func (c *Client) Options(path string) *Request { return c.Request(http.MethodOptions, path, nil) }

// Post starts a POST request. See Request for how body is sent.
func (c *Client) Post(path string, body any) *Request { return c.Request(http.MethodPost, path, body) }

// Put starts a PUT request.
func (c *Client) Put(path string, body any) *Request { return c.Request(http.MethodPut, path, body) }

// Patch starts a PATCH request.
func (c *Client) Patch(path string, body any) *Request {
	return c.Request(http.MethodPatch, path, body)
}

// Request starts a request. A string or []byte body is sent as is; nil sends
// no body; anything else is encoded as JSON. Bodies get
// "Content-Type: application/json" unless a Content-Type is set.
func (c *Client) Request(method, path string, body any) *Request {
	r := &Request{c: c, method: method, path: path, header: c.headers.Clone(), query: url.Values{}}
	switch b := body.(type) {
	case nil:
	case string:
		r.body = []byte(b)
	case []byte:
		r.body = b
	default:
		enc, err := json.Marshal(b)
		if err != nil {
			c.t.Helper()
			c.t.Fatalf("nexgotest: encoding %s %s body: %v", method, path, err)
		}
		r.body = enc
	}
	return r
}

// Request is a request being built, and then its response.
type Request struct {
	c      *Client
	method string
	path   string
	header http.Header
	query  url.Values
	body   []byte
	rec    *httptest.ResponseRecorder
}

// Header sets a request header.
func (r *Request) Header(name, value string) *Request { r.header.Set(name, value); return r }

// Bearer sets "Authorization: Bearer token".
func (r *Request) Bearer(token string) *Request { return r.Header("Authorization", "Bearer "+token) }

// Query adds a query-string value.
func (r *Request) Query(name, value string) *Request { r.query.Add(name, value); return r }

// Do sends the request, if it has not been sent, and returns the recorded
// response.
func (r *Request) Do() *httptest.ResponseRecorder {
	if r.rec != nil {
		return r.rec
	}
	target := r.path
	if len(r.query) > 0 {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + r.query.Encode()
	}
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req := httptest.NewRequest(r.method, target, body)
	req.Header = r.header
	if r.body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	r.rec = httptest.NewRecorder()
	r.c.h.ServeHTTP(r.rec, req)
	return r.rec
}

// Status returns the response status code.
func (r *Request) Status() int { return r.Do().Code }

// Body returns the response body.
func (r *Request) Body() string { return r.Do().Body.String() }

// ExpectStatus checks the status code.
func (r *Request) ExpectStatus(code int) *Request {
	r.c.t.Helper()
	if got := r.Do().Code; got != code {
		r.fail("status %d, want %d", got, code)
	}
	return r
}

// ExpectHeader checks a response header's value.
func (r *Request) ExpectHeader(name, value string) *Request {
	r.c.t.Helper()
	if got := r.Do().Header().Get(name); got != value {
		r.fail("header %s = %q, want %q", name, got, value)
	}
	return r
}

// ExpectBody checks the exact response body (ignoring a trailing newline).
func (r *Request) ExpectBody(want string) *Request {
	r.c.t.Helper()
	if got := strings.TrimSuffix(r.Body(), "\n"); got != want {
		r.fail("body mismatch\n want: %s", want)
	}
	return r
}

// ExpectBodyContains checks that the response body contains s.
func (r *Request) ExpectBodyContains(s string) *Request {
	r.c.t.Helper()
	if !strings.Contains(r.Body(), s) {
		r.fail("body does not contain %q", s)
	}
	return r
}

// ExpectJSON checks that the body is JSON equal to want, ignoring key order
// and whitespace. want is a JSON string or []byte, or any value, which is
// encoded first (so a struct, map or slice can be compared directly).
func (r *Request) ExpectJSON(want any) *Request {
	r.c.t.Helper()
	var wantJSON []byte
	switch w := want.(type) {
	case string:
		wantJSON = []byte(w)
	case []byte:
		wantJSON = w
	default:
		b, err := json.Marshal(w)
		if err != nil {
			r.c.t.Fatalf("nexgotest: encoding expected JSON: %v", err)
		}
		wantJSON = b
	}
	var wv, gv any
	if err := json.Unmarshal(wantJSON, &wv); err != nil {
		r.c.t.Fatalf("nexgotest: expected value is not valid JSON: %v", err)
	}
	if err := json.Unmarshal(r.Do().Body.Bytes(), &gv); err != nil {
		r.fail("body is not valid JSON: %v", err)
		return r
	}
	if !reflect.DeepEqual(wv, gv) {
		r.fail("JSON mismatch\n want: %s\n  got: %s", canonical(wv), canonical(gv))
	}
	return r
}

// Decode decodes the JSON body into v, failing the test if it can't.
func (r *Request) Decode(v any) *Request {
	r.c.t.Helper()
	if err := json.Unmarshal(r.Do().Body.Bytes(), v); err != nil {
		r.fail("decoding body into %T: %v", v, err)
	}
	return r
}

func (r *Request) fail(format string, args ...any) {
	r.c.t.Helper()
	body := r.rec.Body.String()
	if len(body) > 2048 {
		body = body[:2048] + "…"
	}
	args = append([]any{r.method, r.path}, args...)
	r.c.t.Errorf("%s %s: "+format+"\n body: %s", append(args, body)...)
}

// canonical renders a decoded JSON value with sorted keys, for diffs.
func canonical(v any) string {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return "<unprintable>"
	}
	return string(b)
}
