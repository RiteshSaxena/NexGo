package main

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/riteshsaxena/xenon"
	"github.com/riteshsaxena/xenon/examples/basic/config"
	"github.com/riteshsaxena/xenon/examples/basic/users"
	"github.com/riteshsaxena/xenon/xenontest"
)

// Tests use fixed tokens instead of reading the environment.
var testCfg = &config.Config{Port: 3000, AdminToken: "admin-token", UserToken: "user-token"}

func newTestAPI(t *testing.T, opts ...xenon.Option) *xenontest.Client {
	t.Helper()
	opts = append(opts, xenon.WithLogger(slog.New(slog.DiscardHandler)), xenon.WithQuietRoutes(),
		xenon.Override(testCfg))
	app, err := NewApp(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return xenontest.New(t, app)
}

func TestUsersFlow(t *testing.T) {
	api := newTestAPI(t)
	admin := api.WithBearer("admin-token")

	api.Get("/api/health").
		ExpectStatus(200).
		ExpectJSON(`{"status":"ok"}`)
	api.Get("/api/users").
		ExpectStatus(200).
		ExpectJSON(`[{"id":1,"name":"Ada Lovelace","email":"ada@example.com","role":"admin"}]`)
	api.Get("/api/users/1").
		ExpectStatus(200).
		ExpectJSON(users.User{ID: 1, Name: "Ada Lovelace", Email: "ada@example.com", Role: "admin"})
	api.Get("/api/users/99").
		ExpectStatus(404).
		ExpectJSON(`{"statusCode":404,"message":"user not found","error":"Not Found"}`)
	api.Get("/api/users/abc").
		ExpectStatus(400).
		ExpectJSON(`{"statusCode":400,"message":["id must be a valid int"],"error":"Bad Request"}`)
	api.Get("/api/users").Query("limit", "500").
		ExpectStatus(400).
		ExpectJSON(`{"statusCode":400,"message":["limit must not be greater than 100"],"error":"Bad Request"}`)

	grace := users.CreateUserDto{Name: "Grace", Email: "grace@example.com"}
	api.Post("/api/users", grace).
		ExpectStatus(401).
		ExpectJSON(`{"statusCode":401,"message":"missing bearer token","error":"Unauthorized"}`)
	api.Post("/api/users", grace).Bearer("user-token").
		ExpectStatus(403).
		ExpectJSON(`{"statusCode":403,"message":"Forbidden resource","error":"Forbidden"}`)
	admin.Post("/api/users", `{"name":"G","email":"nope","role":"root"}`).
		ExpectStatus(400).
		ExpectJSON(`{"statusCode":400,"error":"Bad Request","message":[
			"name must be longer than or equal to 2 characters",
			"email must be an email",
			"role must be one of the following values: admin, user"]}`)

	var created users.User
	admin.Post("/api/users", grace).
		ExpectStatus(201).
		Decode(&created)
	if created.ID != 2 || created.Role != "user" {
		t.Fatalf("created %+v", created)
	}
	admin.Delete("/api/users/2").ExpectStatus(204).ExpectBody("")
	admin.Delete("/api/users/2").ExpectStatus(404)

	api.Get("/api/nope").ExpectStatus(404)
	api.Put("/api/users", nil).ExpectStatus(405).ExpectHeader("Allow", "GET, POST, HEAD, OPTIONS")

	res := api.Get("/api/health").Do()
	if res.Header().Get("X-Response-Time") == "" || res.Header().Get("X-Request-Id") == "" {
		t.Fatalf("missing global middleware/interceptor headers: %v", res.Header())
	}
}

// fakeRepo replaces the real repository for this test.
type fakeRepo struct{ users.UserRepository }

func (fakeRepo) Create(_ context.Context, u users.User) (users.User, error) { u.ID = 42; return u, nil }
func (fakeRepo) Get(context.Context, int) (users.User, bool, error) {
	return users.User{ID: 7, Name: "Fake"}, true, nil
}

func TestOverrideProvider(t *testing.T) {
	api := newTestAPI(t, xenon.Override[users.UserRepository](fakeRepo{}))
	api.Get("/api/users/7").
		ExpectStatus(200).
		ExpectJSON(`{"id":7,"name":"Fake","email":"","role":""}`)
}

func TestOpenAPIDocument(t *testing.T) {
	api := newTestAPI(t)
	var doc struct {
		Paths map[string]map[string]struct {
			Summary  string                `json:"summary"`
			Security []map[string][]string `json:"security"`
		} `json:"paths"`
	}
	api.Get("/openapi.json").ExpectStatus(200).Decode(&doc)

	create := doc.Paths["/api/users"]["post"]
	if create.Summary != "Create a user" || len(create.Security) != 1 || create.Security[0]["bearer"] == nil {
		t.Fatalf("POST /api/users: %+v", create)
	}
	if list := doc.Paths["/api/users"]["get"]; list.Security != nil {
		t.Fatalf("GET /api/users should be public: %+v", list)
	}
	api.Get("/docs").ExpectStatus(200).ExpectBodyContains("SwaggerUIBundle")
}

func TestConfigFromEnvironment(t *testing.T) {
	t.Setenv("ADMIN_TOKEN", "short")
	t.Setenv("PORT", "http")
	_, err := xenon.Create(AppModule, xenon.WithLogger(slog.New(slog.DiscardHandler)))
	var ce *xenon.ConfigError
	if !errors.As(err, &ce) || strings.Join(ce.Problems, "; ") != "PORT must be a valid int; ADMIN_TOKEN must be longer than or equal to 8 characters" {
		t.Fatalf("got %v", err)
	}
}
