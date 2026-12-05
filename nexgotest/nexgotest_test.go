package nexgotest_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/riteshsaxena/nexgo"
	"github.com/riteshsaxena/nexgo/nexgotest"
)

type user struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type createUser struct {
	Name string `json:"name" validate:"required,min=2"`
}

type usersController struct{}

func (usersController) Routes(r *nexgo.Router) {
	r.Prefix("/users")
	r.Get("/:id", nexgo.Handle(func(c *nexgo.Ctx, in struct {
		ID      int    `param:"id"`
		Verbose bool   `query:"verbose"`
		Auth    string `header:"Authorization"`
	}) (map[string]any, error) {
		return map[string]any{"id": in.ID, "name": "Ada", "verbose": in.Verbose, "auth": in.Auth}, nil
	}))
	r.Post("/", nexgo.Handle(func(c *nexgo.Ctx, in createUser) (user, error) {
		c.SetHeader("Location", "/users/2")
		return user{ID: 2, Name: in.Name}, nil
	}))
}

var appModule = nexgo.Module(nexgo.ModuleOptions{Controllers: []any{func() usersController { return usersController{} }}})

func TestFluentAssertions(t *testing.T) {
	api := nexgotest.New(t, nexgotest.App(t, appModule))

	api.Get("/users/1").
		Query("verbose", "true").
		Bearer("tok").
		ExpectStatus(200).
		ExpectHeader("Content-Type", "application/json; charset=utf-8").
		ExpectJSON(`{"name": "Ada", "id": 1, "verbose": true, "auth": "Bearer tok"}`)

	var created user
	api.WithBearer("x").Post("/users", createUser{Name: "Grace"}).
		ExpectStatus(201).
		ExpectHeader("Location", "/users/2").
		ExpectJSON(user{ID: 2, Name: "Grace"}).
		Decode(&created)
	if created.Name != "Grace" {
		t.Fatalf("decoded %+v", created)
	}

	api.Post("/users", `{"name":"G"}`).
		ExpectStatus(400).
		ExpectBodyContains("name must be longer than or equal to 2 characters")
	api.Get("/nope").ExpectStatus(404).ExpectBody(`{"statusCode":404,"message":"Cannot GET /nope","error":"Not Found"}`)
}

// recorder captures failures instead of failing the real test.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Helper() {}
func (r *recorder) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func TestFailuresAreReported(t *testing.T) {
	rec := &recorder{TB: t}
	api := nexgotest.New(rec, nexgotest.App(t, appModule))
	api.Get("/users/1").
		ExpectStatus(201).
		ExpectHeader("X-Missing", "1").
		ExpectJSON(map[string]any{"id": 1, "name": "Bob", "verbose": false, "auth": ""}).
		ExpectBodyContains("zzz")
	if len(rec.errs) != 4 {
		t.Fatalf("got %d failures: %q", len(rec.errs), rec.errs)
	}
	for _, want := range []string{"GET /users/1: status 200, want 201", "header X-Missing", `"name":"Bob"`, `contain "zzz"`} {
		if !strings.Contains(strings.Join(rec.errs, "\n"), want) {
			t.Errorf("missing %q in:\n%s", want, strings.Join(rec.errs, "\n"))
		}
	}
}
