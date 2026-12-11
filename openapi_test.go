package xenon

import (
	"encoding/json/v2"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

type oaAddress struct {
	City string `json:"city" validate:"required"`
}

type oaUser struct {
	ID        int        `json:"id"`
	Name      string     `json:"name"`
	Email     string     `json:"email,omitempty"`
	Tags      []string   `json:"tags"`
	Address   *oaAddress `json:"address,omitempty"`
	CreatedAt time.Time  `json:"createdAt"`
	Friends   []oaUser   `json:"friends,omitempty"` // recursive
	internal  int
}

type oaPage[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total"`
}

type oaListIn struct {
	Page   int      `query:"page" default:"1" validate:"min=1"`
	Limit  int      `query:"limit" default:"20" validate:"min=1,max=100" doc:"Page size"`
	Role   string   `query:"role" validate:"omitempty,oneof=admin user"`
	IDs    []int    `query:"id"`
	Trace  string   `header:"X-Trace-Id"`
	Auth   string   `header:"Authorization"`
	Search *string  `query:"q"`
	Sort   []string `query:"sort" validate:"max=3"`
}

type oaCreateIn struct {
	OrgID string `param:"org"`
	Name  string `json:"name" validate:"required,min=2,max=50"`
	Email string `json:"email" validate:"required,email"`
	Age   int    `json:"age" validate:"omitempty,min=18"`
	Site  string `json:"site,omitempty" validate:"omitempty,url"`
	Role  string `json:"role" validate:"oneof=admin user"`
	Score int64  `json:"score,string"`
}

type oaAuthGuard struct{}

func (oaAuthGuard) CanActivate(*Ctx) (bool, error) { return true, nil }
func (oaAuthGuard) OpenAPISecurity() string        { return "bearer" }

type OAUsersController struct{}

func (OAUsersController) Routes(r *Router) {
	r.Prefix("/orgs/:org/users")
	r.Get("/", Handle(func(c *Ctx, in oaListIn) (oaPage[oaUser], error) { return oaPage[oaUser]{}, nil }),
		Summary("List users"), Description("Paginated."))
	r.Post("/", Handle(func(c *Ctx, in oaCreateIn) (*oaUser, error) { return &oaUser{}, nil }),
		Guards(oaAuthGuard{}), Returns(409, ErrorBody{}))
	r.Get("/:id", Respond(func(c *Ctx) (oaUser, error) { return oaUser{}, nil }), Returns(404, ErrorBody{}), Deprecated())
	r.Delete("/:id", func(c *Ctx) error { return c.NoContent(204) }, HTTPCode(204), OperationID("removeUser"), Security())
	r.Get("/:id/avatar", Respond(func(c *Ctx) ([]byte, error) { return nil, nil }))
	r.Get("/internal", func(c *Ctx) error { return nil }, Hidden())
	r.Group("/admin", func(g *Router) {
		g.Tags("Admin").Security("apiKey")
		g.Get("/stats", Respond(func(c *Ctx) (map[string]int, error) { return nil, nil }))
	})
}

func TestOpenAPIGeneration(t *testing.T) {
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() OAUsersController { return OAUsersController{} }}}),
		WithOpenAPI(OpenAPIOptions{
			Title: "Users <API>", Version: "1.2.0", Servers: []string{"https://api.example.com"},
			SecuritySchemes: map[string]SecurityScheme{"bearer": BearerAuth("JWT"), "apiKey": APIKeyAuth("header", "X-API-Key")},
		}))
	app.SetGlobalPrefix("/v1")
	raw, err := app.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	checkSpec(t, raw)
	var doc oaDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.OpenAPI != "3.1.0" || doc.Info.Title != "Users <API>" || doc.Servers[0].URL != "https://api.example.com" {
		t.Fatalf("header: %+v", doc)
	}
	enc := func(v any) string { b, _ := json.Marshal(v, json.Deterministic(true)); return string(b) }
	expect := func(what string, got any, want string) {
		t.Helper()
		if s := enc(got); s != want {
			t.Errorf("%s\n got: %s\nwant: %s", what, s, want)
		}
	}

	list := doc.Paths["/v1/orgs/{org}/users"].Get
	if list == nil {
		t.Fatalf("paths: %v", doc.Paths)
	}
	expect("list op", []any{list.OperationID, list.Summary, list.Description, list.Tags}, `["getV1OrgsByOrgUsers","List users","Paginated.",["OAUsers"]]`)
	expect("list params", list.Parameters, `[`+
		`{"name":"page","in":"query","schema":{"type":"integer","format":"int64","default":1,"minimum":1}},`+
		`{"name":"limit","in":"query","description":"Page size","schema":{"type":"integer","format":"int64","description":"Page size","default":20,"minimum":1,"maximum":100}},`+
		`{"name":"role","in":"query","schema":{"type":"string","enum":["admin","user"]}},`+
		`{"name":"id","in":"query","schema":{"type":"array","items":{"type":"integer","format":"int64"}}},`+
		`{"name":"X-Trace-Id","in":"header","schema":{"type":"string"}},`+
		`{"name":"q","in":"query","schema":{"type":"string"}},`+
		`{"name":"sort","in":"query","schema":{"type":"array","items":{"type":"string"},"maxItems":3}},`+
		`{"name":"org","in":"path","required":true,"schema":{"type":"string"}}]`)
	expect("list responses", list.Responses, `{"200":{"description":"OK","content":{"application/json":{"schema":{"$ref":"#/components/schemas/oaPage_github.com_riteshsaxena_xenon.oaUser"}}}},`+
		`"400":{"description":"Bad Request","content":{"application/json":{"schema":{"$ref":"#/components/schemas/ErrorBody"}}}}}`)
	if list.Security != nil {
		t.Errorf("list should inherit security, got %v", *list.Security)
	}

	create := doc.Paths["/v1/orgs/{org}/users"].Post
	expect("create params", create.Parameters, `[{"name":"org","in":"path","required":true,"schema":{"type":"string"}}]`)
	expect("create body", create.RequestBody, `{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/oaCreateIn"}}}}`)
	expect("create security", create.Security, `[{"bearer":[]}]`)
	expect("create responses", keys(create.Responses), `["201","400","403","409"]`)
	expect("create body schema", doc.Components.Schemas["oaCreateIn"], `{"type":"object","properties":{`+
		`"name":{"type":"string","minLength":2,"maxLength":50},`+
		`"email":{"type":"string","format":"email"},`+
		`"age":{"type":"integer","format":"int64","minimum":18},`+
		`"site":{"type":"string","format":"uri"},`+
		`"role":{"type":"string","enum":["admin","user"]},`+
		`"score":{"type":"string","format":"integer"}},"required":["name","email"]}`)

	expect("user schema", doc.Components.Schemas["oaUser"], `{"type":"object","properties":{`+
		`"id":{"type":"integer","format":"int64"},"name":{"type":"string"},"email":{"type":"string"},`+
		`"tags":{"type":"array","items":{"type":"string"}},"address":{"$ref":"#/components/schemas/oaAddress"},`+
		`"createdAt":{"type":"string","format":"date-time"},"friends":{"type":"array","items":{"$ref":"#/components/schemas/oaUser"}}}}`)

	get := doc.Paths["/v1/orgs/{org}/users/{id}"].Get
	expect("get", []any{get.Deprecated, keys(get.Responses), len(get.Parameters)}, `[true,["200","404"],2]`)
	del := doc.Paths["/v1/orgs/{org}/users/{id}"].Delete
	expect("delete", []any{del.OperationID, del.Responses, del.Security}, `["removeUser",{"204":{"description":"No Content"}},[]]`)
	avatar := doc.Paths["/v1/orgs/{org}/users/{id}/avatar"].Get
	expect("avatar", avatar.Responses["200"], `{"description":"OK","content":{"application/octet-stream":{"schema":{"type":"string","format":"binary"}}}}`)
	stats := doc.Paths["/v1/orgs/{org}/users/admin/stats"].Get
	expect("stats", []any{stats.Tags, stats.Security, stats.Responses["200"].Content["application/json"].Schema},
		`[["Admin"],[{"apiKey":[]}],{"type":"object","additionalProperties":{"type":"integer","format":"int64"}}]`)
	if _, ok := doc.Paths["/v1/orgs/{org}/users/internal"]; ok {
		t.Error("hidden route documented")
	}
	if doc.Components.SecuritySchemes["bearer"].BearerFormat != "JWT" {
		t.Errorf("schemes: %+v", doc.Components.SecuritySchemes)
	}

	// Served, with the docs page escaping the title.
	rec := serveReq(app, httptest.NewRequest("GET", "/openapi.json", nil))
	if rec.Code != 200 || rec.Body.String() != string(raw) || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("spec endpoint: %d %s", rec.Code, rec.Header())
	}
	rec = serveReq(app, httptest.NewRequest("GET", "/docs", nil))
	if body := rec.Body.String(); rec.Code != 200 || !strings.Contains(body, "<title>Users &lt;API&gt;</title>") || !strings.Contains(body, `"url":"/openapi.json"`) {
		t.Fatalf("docs page: %d %s", rec.Code, body)
	}
}

func TestOpenAPIUnknownSecurityScheme(t *testing.T) {
	ctrl := ctrlFunc(func(r *Router) { r.Get("/", func(c *Ctx) error { return nil }, Security("oauth")) })
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}), WithOpenAPI(OpenAPIOptions{}))
	if err := app.Init(); err == nil || !strings.Contains(err.Error(), `security scheme "oauth"`) {
		t.Fatalf("got %v", err)
	}
}

func TestOpenAPIWithoutOptionAndNoRequestCost(t *testing.T) {
	app := benchApp(t)
	raw, err := app.OpenAPI()
	if err != nil || !strings.Contains(string(raw), `"/api/users/{id}"`) {
		t.Fatalf("%v %s", err, raw)
	}
	checkSpec(t, raw)
	if rec := serveReq(app, httptest.NewRequest("GET", "/openapi.json", nil)); rec.Code != 404 {
		t.Fatalf("spec served without WithOpenAPI: %d", rec.Code)
	}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// checkSpec verifies invariants OpenAPI tools rely on: every $ref resolves
// and every templated path parameter is declared on each operation.
func checkSpec(t *testing.T, raw []byte) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	schemas, _ := doc["components"].(map[string]any)["schemas"].(map[string]any)
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if ref, ok := v["$ref"].(string); ok {
				if _, ok := schemas[strings.TrimPrefix(ref, "#/components/schemas/")]; !ok {
					t.Errorf("dangling $ref %s", ref)
				}
			}
			for _, e := range v {
				walk(e)
			}
		case []any:
			for _, e := range v {
				walk(e)
			}
		}
	}
	walk(doc)
	for path, item := range doc["paths"].(map[string]any) {
		for method, op := range item.(map[string]any) {
			declared := map[string]bool{}
			params, _ := op.(map[string]any)["parameters"].([]any)
			for _, p := range params {
				if p := p.(map[string]any); p["in"] == "path" {
					declared[p["name"].(string)] = true
				}
			}
			for _, name := range pathParamNames(strings.NewReplacer("{", ":", "}", "").Replace(path)) {
				if !declared[name] {
					t.Errorf("%s %s: path parameter %q not declared", method, path, name)
				}
			}
		}
	}
}
