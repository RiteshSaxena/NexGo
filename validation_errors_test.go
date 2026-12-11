package xenon

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Structured validation errors, Optional fields, strict bodies and custom
// messages.

func ctrlApp(t *testing.T, routes func(r *Router), opts ...Option) *App {
	t.Helper()
	ctrl := ctrlFunc(routes)
	app := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}}), opts...)
	if err := app.Init(); err != nil {
		t.Fatal(err)
	}
	return app
}

type orderLine struct {
	SKU string `json:"sku" validate:"required"`
	Qty int    `json:"qty" validate:"min=1"`
}

type createOrder struct {
	Email string      `json:"email" validate:"required,email"`
	Items []orderLine `json:"items"`
}

type dateRange struct {
	From string `json:"from" validate:"datetime=2006-01-02"`
	To   string `json:"to" validate:"datetime=2006-01-02"`
}

func (d *dateRange) Validate() error {
	if d.To < d.From {
		return NewValidationError(FieldError{Field: "to", Rule: "after", Param: "from", Message: "to must not be before from"})
	}
	return nil
}

func TestValidationErrorDefaultBodyIsUnchanged(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Post("/orders", Handle(func(c *Ctx, in createOrder) (string, error) { return "ok", nil }))
	})
	code, body := call(t, app, "POST", "/orders", `{"email":"nope","items":[{"sku":"a","qty":1},{"sku":"","qty":0}]}`)
	want := `{"statusCode":400,"message":["email must be an email","items.1.sku should not be empty","items.1.qty must not be less than 1"],"error":"Bad Request"}`
	if code != 400 || body != want {
		t.Fatalf("%d %s", code, body)
	}
}

func TestValidationErrorFieldsAndStatus(t *testing.T) {
	var got *ValidationError
	var asHTTP *HTTPError
	capture := FilterFunc(func(c *Ctx, err error) error {
		errors.As(err, &asHTTP)
		if errors.As(err, &got) {
			return c.JSON(got.Status, map[string]any{"errors": got.Errors})
		}
		return err
	})
	app := ctrlApp(t, func(r *Router) {
		r.Post("/orders", Handle(func(c *Ctx, in createOrder) (string, error) { return "ok", nil }), Filters(capture))
		r.Post("/ranges", Handle(func(c *Ctx, in dateRange) (string, error) { return "ok", nil }), Filters(capture))
		r.Post("/taken", func(c *Ctx) error {
			return NewValidationError(FieldError{Field: "email", Rule: "unique", Message: "email is already taken"})
		})
	}, WithValidationStatus(http.StatusUnprocessableEntity))

	code, body := call(t, app, "POST", "/orders", `{"email":"a@b.co","items":[{"sku":"a","qty":0}]}`)
	if code != 422 || body != `{"errors":[{"field":"items.0.qty","in":"body","rule":"min","param":"1","message":"items.0.qty must not be less than 1"}]}` {
		t.Fatalf("%d %s", code, body)
	}
	if asHTTP == nil || asHTTP.Status != 422 {
		t.Fatalf("errors.As *HTTPError: %+v", asHTTP)
	}

	// A Validate method's ValidationError gets the app's status too.
	code, body = call(t, app, "POST", "/ranges", `{"from":"2026-03-01","to":"2026-02-01"}`)
	if code != 422 || !strings.Contains(body, `"rule":"after"`) {
		t.Fatalf("%d %s", code, body)
	}
	// So does one returned from a handler, through the default filter.
	code, body = call(t, app, "POST", "/taken", "")
	if code != 422 || body != `{"statusCode":422,"message":["email is already taken"],"error":"Unprocessable Entity"}` {
		t.Fatalf("%d %s", code, body)
	}
	// Malformed JSON uses the validation status too.
	if code, body := call(t, app, "POST", "/orders", `{`); code != 422 || !strings.Contains(body, `"invalid JSON body"`) {
		t.Fatalf("malformed JSON: %d %s", code, body)
	}

	defer func() {
		if recover() == nil {
			t.Fatal("WithValidationStatus(200) should panic")
		}
	}()
	WithValidationStatus(200)
}

func TestMessageTagAndDatetime(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Post("/tasks", Handle(func(c *Ctx, in struct {
			DueDate string `json:"dueDate" validate:"omitempty,datetime=2006-01-02" message:"Due date must use YYYY-MM-DD"`
			Title   string `json:"title" validate:"required,max=5"`
		}) (string, error) {
			return "ok", nil
		}))
	})
	code, body := call(t, app, "POST", "/tasks", `{"dueDate":"05/01/2026","title":"toolong"}`)
	if code != 400 || !strings.Contains(body, `["Due date must use YYYY-MM-DD","title must be shorter than or equal to 5 characters"]`) {
		t.Fatalf("%d %s", code, body)
	}
	if code, body := call(t, app, "POST", "/tasks", `{"dueDate":"2026-01-05","title":"ok"}`); code != 201 {
		t.Fatalf("%d %s", code, body)
	}

	ctrl := ctrlFunc(func(r *Router) {
		r.Post("/x", Handle(func(c *Ctx, in struct {
			Name string `json:"name" message:"orphan"`
		}) (string, error) {
			return "", nil
		}))
	})
	if err := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}})).Init(); err == nil ||
		!strings.Contains(err.Error(), "message tag but no validate rules") {
		t.Fatalf("message without rules: %v", err)
	}

	_, err := LoadConfig[struct {
		Port int `env:"PORT" validate:"required" message:"Set PORT to the port to listen on"`
	}](ConfigLookup(func(string) (string, bool) { return "", false }))
	if err == nil || !strings.Contains(err.Error(), "Set PORT to the port to listen on") {
		t.Fatalf("config message: %v", err)
	}
}

type address struct {
	City string `json:"city" validate:"required"`
}

type updateTask struct {
	Title    Optional[string]  `json:"title" validate:"min=1"`
	DueDate  Optional[string]  `json:"dueDate" validate:"datetime=2006-01-02"`
	Assignee Optional[int]     `json:"assigneeId" validate:"min=1"`
	Address  Optional[address] `json:"address"`
}

func describe[T any](o Optional[T]) string {
	switch {
	case !o.Present:
		return "absent"
	case o.Null:
		return "null"
	}
	b, _ := json.Marshal(o.Value)
	return string(b)
}

func TestOptionalTellsAbsentFromNull(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Patch("/tasks/:id", Handle(func(c *Ctx, in struct {
			ID int `param:"id"`
			updateTask
		}) (string, error) {
			return describe(in.Title) + " " + describe(in.DueDate) + " " + describe(in.Assignee) + " " + describe(in.Address), nil
		}))
	})
	for _, tc := range []struct {
		body string
		code int
		want string
	}{
		{`{}`, 200, "absent absent absent absent"},
		{`{"dueDate":null,"assigneeId":null}`, 200, "absent null null absent"},
		{`{"title":"x","dueDate":"2026-01-05","assigneeId":7,"address":{"city":"Pune"}}`, 200, `"x" "2026-01-05" 7 {"city":"Pune"}`},
		{`{"address":null}`, 200, "absent absent absent null"},
		{`{"title":""}`, 400, "title must be longer than or equal to 1"},
		{`{"dueDate":"5/1/2026"}`, 400, "dueDate must be a date/time in the format 2006-01-02"},
		{`{"assigneeId":0}`, 400, "assigneeId must not be less than 1"},
		{`{"address":{}}`, 400, "address.city should not be empty"},
	} {
		code, body := call(t, app, "PATCH", "/tasks/1", tc.body)
		if code != tc.code || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s, want %d containing %q", tc.body, code, body, tc.code, tc.want)
		}
	}
}

func TestOptionalRequiredAndEncoding(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Put("/x", Handle(func(c *Ctx, in struct {
			Name Optional[string] `json:"name" validate:"required"`
		}) (string, error) {
			return in.Name.Value, nil
		}))
	})
	for body, code := range map[string]int{`{}`: 400, `{"name":null}`: 400, `{"name":"a"}`: 200} {
		if got, _ := call(t, app, "PUT", "/x", body); got != code {
			t.Errorf("%s: %d, want %d", body, got, code)
		}
	}

	type out struct {
		A Optional[int] `json:"a,omitzero"`
		B Optional[int] `json:"b"`
		C Optional[int] `json:"c"`
	}
	b, err := json.Marshal(out{B: Optional[int]{Present: true, Null: true}, C: Some(3)})
	if err != nil || string(b) != `{"b":null,"c":3}` {
		t.Fatalf("%s %v", b, err)
	}
	if v, ok := Some("x").Get(); !ok || v != "x" {
		t.Fatal("Get")
	}

	ctrl := ctrlFunc(func(r *Router) {
		r.Get("/q", Handle(func(c *Ctx, in struct {
			Page Optional[int] `query:"page"`
		}) (string, error) {
			return "", nil
		}))
	})
	if err := mustApp(t, Module(ModuleOptions{Controllers: []any{func() ctrlFunc { return ctrl }}})).Init(); err == nil {
		t.Fatal("Optional query field should be a startup error")
	}
}

func TestOptionalOpenAPI(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Patch("/tasks", Handle(func(c *Ctx, in updateTask) (string, error) { return "", nil }))
	}, WithValidationStatus(422))
	spec, err := app.OpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"dueDate":{"oneOf":[{"type":"string","format":"date"},{"type":"null"}]}`,
		`"assigneeId":{"oneOf":[{"type":"integer","format":"int64","minimum":1},{"type":"null"}]}`,
		`"422":`,
	} {
		if !strings.Contains(string(spec), want) {
			t.Errorf("spec lacks %s:\n%s", want, spec)
		}
	}
}

func TestStrictBody(t *testing.T) {
	routes := func(r *Router) {
		r.Post("/orders", Handle(func(c *Ctx, in createOrder) (string, error) { return "ok", nil }))
		r.Patch("/tasks", Handle(func(c *Ctx, in updateTask) (string, error) { return "ok", nil }))
		r.Post("/raw", func(c *Ctx) error {
			var v struct {
				Name string `json:"name"`
			}
			if err := c.Bind(&v); err != nil {
				return err
			}
			return c.Text(200, v.Name)
		})
	}
	lenient := ctrlApp(t, routes)
	if code, _ := call(t, lenient, "POST", "/orders", `{"email":"a@b.co","colour":"red"}`); code != 201 {
		t.Fatalf("unknown keys are accepted by default: %d", code)
	}

	app := ctrlApp(t, routes, WithStrictBody(), WithValidationStatus(422))
	for _, tc := range []struct{ path, body, field string }{
		{"/orders", `{"email":"a@b.co","colour":"red"}`, "colour"},
		{"/orders", `{"email":"a@b.co","items":[{"sku":"a","qty":1,"price":3}]}`, "items.0.price"},
		{"/tasks", `{"address":{"city":"Pune","zip":"1"}}`, "address.zip"},
		{"/raw", `{"name":"a","nmae":"b"}`, "nmae"},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		if tc.path == "/tasks" {
			req.Method = http.MethodPatch
		}
		rec := serveReq(app, req)
		want := `{"statusCode":422,"message":["` + tc.field + ` is not an allowed field"],"error":"Unprocessable Entity"}`
		if rec.Code != 422 || rec.Body.String() != want {
			t.Errorf("%s %s: %d %s", tc.path, tc.body, rec.Code, rec.Body)
		}
	}
	if code, body := call(t, app, "POST", "/orders", `{"email":"a@b.co","items":[{"sku":"a","qty":1}]}`); code != 201 {
		t.Fatalf("known keys: %d %s", code, body)
	}

	_, err := Create(Module(ModuleOptions{}), append(quiet, WithStrictBody(), WithJSONCodec(otherCodec{}))...)
	if err == nil || !strings.Contains(err.Error(), "WithStrictBody") {
		t.Fatalf("strict with a custom codec: %v", err)
	}
}

type otherCodec struct{}

func (otherCodec) Encode(w io.Writer, v any) error { return json.MarshalWrite(w, v) }
func (otherCodec) Decode(r io.Reader, v any) error { return json.UnmarshalRead(r, v) }

type plainCheck struct {
	A int `json:"a"`
	B int `json:"b"`
}

func (p *plainCheck) Validate() error {
	if p.A > p.B {
		return errors.New("a must not exceed b")
	}
	return nil
}

func TestPlainValidateErrorUsesValidationStatus(t *testing.T) {
	routes := func(r *Router) {
		r.Post("/p", Handle(func(c *Ctx, in plainCheck) (string, error) { return "ok", nil }))
	}
	for status, want := range map[int]string{
		400: `{"statusCode":400,"message":["a must not exceed b"],"error":"Bad Request"}`,
		422: `{"statusCode":422,"message":["a must not exceed b"],"error":"Unprocessable Entity"}`,
	} {
		app := ctrlApp(t, routes, WithValidationStatus(status))
		if code, body := call(t, app, "POST", "/p", `{"a":2,"b":1}`); code != status || body != want {
			t.Errorf("%d: %d %s", status, code, body)
		}
	}
}

// --- Wrong value types, malformed JSON and unconvertible param/query/header
// values are ValidationErrors: they name the field and use the validation
// status.

type typedBody struct {
	Title string           `json:"title"`
	Flag  bool             `json:"flag"`
	Small int8             `json:"small"`
	Ratio float64          `json:"ratio"`
	When  time.Time        `json:"when"`
	Due   Optional[string] `json:"dueDate"`
	Tags  []string         `json:"tags"`
	Thumb struct {
		Size int `json:"size"`
	} `json:"thumbnail"`
	Meta map[string]int `json:"meta"`
}

func TestTypeErrorsAreValidationErrors(t *testing.T) {
	var got *ValidationError
	capture := FilterFunc(func(c *Ctx, err error) error {
		got = nil
		errors.As(err, &got)
		return err
	})
	app := ctrlApp(t, func(r *Router) {
		r.Post("/b", Handle(func(c *Ctx, in typedBody) (string, error) { return "ok", nil }), Filters(capture))
		r.Get("/q/:id", Handle(func(c *Ctx, in struct {
			ID    int   `param:"id"`
			Sub   bool  `query:"includeSubtasks"`
			Pages []int `query:"page"`
			Trace int   `header:"X-Trace"`
		}) (string, error) {
			return "ok", nil
		}), Filters(capture))
		r.Post("/raw", func(c *Ctx) error {
			var v typedBody
			if err := c.Bind(&v); err != nil {
				return err
			}
			return c.Text(200, "ok")
		}, Filters(capture))
	}, WithValidationStatus(422))

	for _, tc := range []struct {
		method, path, body          string
		field, in, rule, param, msg string
	}{
		{"POST", "/b", `{"title":5}`, "title", "body", "type", "string", "title must be a string"},
		{"POST", "/b", `{"flag":"yes"}`, "flag", "body", "type", "boolean", "flag must be a boolean"},
		{"POST", "/b", `{"small":1000}`, "small", "body", "type", "integer", "small must be an integer from -128 to 127"},
		{"POST", "/b", `{"ratio":"x"}`, "ratio", "body", "type", "number", "ratio must be a number"},
		{"POST", "/b", `{"when":"bad"}`, "when", "body", "type", "date-time", "when must be an RFC 3339 date-time"},
		{"POST", "/b", `{"dueDate":5}`, "dueDate", "body", "type", "string", "dueDate must be a string"},
		{"POST", "/b", `{"tags":"a"}`, "tags", "body", "type", "array", "tags must be an array"},
		{"POST", "/b", `{"thumbnail":{"size":"big"}}`, "thumbnail.size", "body", "type", "integer", "thumbnail.size must be an integer"},
		{"POST", "/b", `{"meta":{"a":"b"}}`, "meta.a", "body", "type", "integer", "meta.a must be an integer"},
		{"POST", "/b", `[1]`, "", "body", "type", "object", "body must be an object"},
		{"POST", "/b", `{"title":`, "", "body", "json", "", "invalid JSON body"},
		{"POST", "/raw", `{"title":5}`, "title", "body", "type", "string", "title must be a string"},
		{"GET", "/q/abc", "", "id", "path", "type", "int", "id must be a valid int"},
		{"GET", "/q/1?includeSubtasks=yes", "", "includeSubtasks", "query", "type", "bool", "includeSubtasks must be a valid bool"},
		{"GET", "/q/1?page=1&page=x", "", "page", "query", "type", "int", "each value in page must be a valid int"},
	} {
		code, body := call(t, app, tc.method, tc.path, tc.body)
		want := FieldError{Field: tc.field, In: tc.in, Rule: tc.rule, Param: tc.param, Message: tc.msg}
		if code != 422 || got == nil || len(got.Errors) != 1 || got.Errors[0] != want {
			t.Errorf("%s %s %s: %d %s, errors %+v, want %+v", tc.method, tc.path, tc.body, code, body, got, want)
		}
	}
	req := httptest.NewRequest("GET", "/q/1", nil)
	req.Header.Set("X-Trace", "x")
	if rec := serveReq(app, req); rec.Code != 422 || got == nil || got.Errors[0].Field != "X-Trace" || got.Errors[0].In != "header" {
		t.Errorf("header: %d %s", rec.Code, rec.Body)
	}
	// The default body lists the message.
	plain := ctrlApp(t, func(r *Router) {
		r.Post("/b", Handle(func(c *Ctx, in typedBody) (string, error) { return "ok", nil }))
	})
	if code, body := call(t, plain, "POST", "/b", `{"title":5}`); code != 400 ||
		body != `{"statusCode":400,"message":["title must be a string"],"error":"Bad Request"}` {
		t.Errorf("default: %d %s", code, body)
	}
}

// --- FieldError.In tells a filter where a value came from, so a bad path ID
// can become a 404 while bad query values stay validation errors.

func TestFieldErrorInAndPathIDAs404(t *testing.T) {
	notFoundForBadIDs := FilterFunc(func(c *Ctx, err error) error {
		var ve *ValidationError
		if errors.As(err, &ve) && len(ve.Errors) == 1 && ve.Errors[0].In == "path" && ve.Errors[0].Rule == "type" {
			return NotFound("Resource was not found")
		}
		return err
	})
	var got *ValidationError
	capture := FilterFunc(func(c *Ctx, err error) error { errors.As(err, &got); return err })
	app := ctrlApp(t, func(r *Router) {
		r.Get("/tasks/:id", Handle(func(c *Ctx, in struct {
			ID    int `param:"id"`
			Limit int `query:"limit" validate:"max=50"`
		}) (string, error) {
			return "ok", nil
		}), Filters(capture, notFoundForBadIDs))
	}, WithValidationStatus(422))
	if code, body := call(t, app, "GET", "/tasks/abc", ""); code != 404 || !strings.Contains(body, "Resource was not found") {
		t.Errorf("bad id: %d %s", code, body)
	}
	if code, _ := call(t, app, "GET", "/tasks/1?limit=99", ""); code != 422 || got == nil || got.Errors[0].In != "query" {
		t.Errorf("query rule: %d %+v", code, got)
	}
}

// A codec that implements StrictDecoder can be combined with WithStrictBody.
type strictCodec struct{ otherCodec }

func (strictCodec) DecodeStrict(r io.Reader, v any) error {
	return json.UnmarshalRead(r, v, json.RejectUnknownMembers(true))
}

func TestStrictBodyWithStrictDecoderCodec(t *testing.T) {
	app := ctrlApp(t, func(r *Router) {
		r.Post("/orders", Handle(func(c *Ctx, in createOrder) (string, error) { return "ok", nil }))
	}, WithJSONCodec(strictCodec{}), WithStrictBody(), WithValidationStatus(422))
	code, body := call(t, app, "POST", "/orders", `{"email":"a@b.co","items":[{"sku":"a","qty":1,"price":3}]}`)
	if code != 422 || !strings.Contains(body, "items.0.price is not an allowed field") {
		t.Fatalf("%d %s", code, body)
	}
	if code, _ := call(t, app, "POST", "/orders", `{"email":"a@b.co"}`); code != 201 {
		t.Fatalf("known keys: %d", code)
	}
}
