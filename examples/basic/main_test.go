package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/riteshsaxena/nexgo"
	"github.com/riteshsaxena/nexgo/examples/basic/config"
	"github.com/riteshsaxena/nexgo/examples/basic/users"
)

var testCfg = config.Config{AdminToken: "admin", UserToken: "user"}

func newTestApp(t *testing.T, opts ...nexgo.Option) *nexgo.App {
	t.Helper()
	opts = append(opts, nexgo.WithLogger(slog.New(slog.DiscardHandler)))
	app, err := NewApp(testCfg, opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	return app
}

func do(t *testing.T, app http.Handler, method, path, token, body string) (int, string, http.Header) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, strings.TrimSpace(string(b)), rec.Header()
}

func TestUsersFlow(t *testing.T) {
	app := newTestApp(t)

	cases := []struct {
		name, method, path, token, body string
		wantCode                        int
		wantBody                        string
	}{
		{"health", "GET", "/api/health", "", "", 200, `{"status":"ok"}`},
		{"list seeded", "GET", "/api/users", "", "", 200, `[{"id":1,"name":"Ada Lovelace","email":"ada@example.com","role":"admin"}]`},
		{"get one", "GET", "/api/users/1", "", "", 200, `{"id":1,"name":"Ada Lovelace","email":"ada@example.com","role":"admin"}`},
		{"not found", "GET", "/api/users/99", "", "", 404, `{"statusCode":404,"message":"user not found","error":"Not Found"}`},
		{"bad id", "GET", "/api/users/abc", "", "", 400, `{"statusCode":400,"message":"id must be a valid int","error":"Bad Request"}`},
		{"bad query", "GET", "/api/users?limit=500", "", "", 400, `{"statusCode":400,"message":["limit must not be greater than 100"],"error":"Bad Request"}`},
		{"no token", "POST", "/api/users", "", `{"name":"Grace","email":"grace@example.com"}`, 401, `{"statusCode":401,"message":"missing bearer token","error":"Unauthorized"}`},
		{"wrong role", "POST", "/api/users", "user", `{"name":"Grace","email":"grace@example.com"}`, 403, `{"statusCode":403,"message":"Forbidden resource","error":"Forbidden"}`},
		{"invalid dto", "POST", "/api/users", "admin", `{"name":"G","email":"nope","role":"root"}`, 400,
			`{"statusCode":400,"message":["name must be longer than or equal to 2 characters","email must be an email","role must be one of the following values: admin, user"],"error":"Bad Request"}`},
		{"create", "POST", "/api/users", "admin", `{"name":"Grace","email":"grace@example.com"}`, 201, `{"id":2,"name":"Grace","email":"grace@example.com","role":"user"}`},
		{"delete", "DELETE", "/api/users/2", "admin", "", 204, ``},
		{"delete again", "DELETE", "/api/users/2", "admin", "", 404, `{"statusCode":404,"message":"user not found","error":"Not Found"}`},
		{"unknown route", "GET", "/api/nope", "", "", 404, `{"statusCode":404,"message":"Cannot GET /api/nope","error":"Not Found"}`},
		{"wrong method", "PUT", "/api/users", "", "", 405, `{"statusCode":405,"message":"Method Not Allowed","error":"Method Not Allowed"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body, _ := do(t, app, tc.method, tc.path, tc.token, tc.body)
			if code != tc.wantCode || body != tc.wantBody {
				t.Fatalf("got %d %s\nwant %d %s", code, body, tc.wantCode, tc.wantBody)
			}
		})
	}

	_, _, h := do(t, app, "GET", "/api/health", "", "")
	if h.Get("X-Response-Time") == "" || h.Get("X-Request-Id") == "" {
		t.Fatalf("missing global middleware/interceptor headers: %v", h)
	}
}

// fakeRepo replaces the real repository for this test.
type fakeRepo struct{ users.UserRepository }

func (fakeRepo) Create(_ context.Context, u users.User) (users.User, error) { u.ID = 42; return u, nil }
func (fakeRepo) Get(context.Context, int) (users.User, bool, error) {
	return users.User{ID: 7, Name: "Fake"}, true, nil
}

func TestOverrideProvider(t *testing.T) {
	app := newTestApp(t, nexgo.Override[users.UserRepository](fakeRepo{}))
	code, body, _ := do(t, app, "GET", "/api/users/7", "", "")
	if code != 200 || body != `{"id":7,"name":"Fake","email":"","role":""}` {
		t.Fatalf("got %d %s", code, body)
	}
	svc := nexgo.MustGet[*users.UsersService](app)
	if svc == nil {
		t.Fatal("expected UsersService from app.Get")
	}
}
