# Request input and validation

Typed handlers receive their input as a struct (a DTO). NexGo fills it from
the request, converts each value to the field's type, validates it, and only
then calls your handler.

```go
type ListOrdersInput struct {
	OrgID   string   `param:"orgId"`
	Status  string   `query:"status" validate:"omitempty,oneof=open paid shipped"`
	Page    int      `query:"page" default:"1" validate:"min=1"`
	Limit   int      `query:"limit" default:"20" validate:"min=1,max=100"`
	Tags    []string `query:"tag"`
	TraceID string   `header:"X-Trace-Id"`
}

func (c *OrdersController) list(ctx *nexgo.Ctx, in ListOrdersInput) ([]Order, error) { ... }

r.Get("/orgs/:orgId/orders", nexgo.Handle(c.list))
```

`GET /orgs/acme/orders?status=paid&page=2&tag=a&tag=b` produces
`{OrgID:"acme" Status:"paid" Page:2 Limit:20 Tags:[a b] ...}`.

## Where values come from

| Tag | Source | Notes |
|---|---|---|
| `param:"name"` | path parameter `:name` | |
| `query:"name"` | query string | slice fields collect repeated keys (`?id=1&id=2`) |
| `header:"Name"` | request header | |
| `default:"value"` | used when the source value is missing or empty | works with `param`, `query` and `header`; on a slice `query` field it is a comma-separated list (`default:"a,b"`) |
| *(no source tag)* | JSON body | uses the field's `json` tag; `json:"-"` fields are skipped |

An empty tag value uses the Go field name: `param:""` on `ID` reads `:ID`.

These are checked when the app starts, and `Init` fails naming the field:

- a `default` that doesn't convert to the field's type, or that breaks the
  field's own rules (`default:"0" validate:"min=1"`). With `omitempty`, a
  zero default is fine.
- a `param` name that isn't a parameter of the route path (`param:"*"`
  reads a `*` wildcard)
- `param`, `query` or `header` tags inside a nested struct field. They only
  work on fields of the input struct itself or of embedded structs, so
  embed the struct or move the fields up.

Fields tagged `param`, `query` or `header` can be `string`, `bool`, any
`int`/`uint` size, `float32`/`float64`, or any type implementing
`encoding.TextUnmarshaler` (UUIDs, `time.Time` in RFC 3339, custom IDs).
A value that can't be converted is rejected with `400`:

```json
{"statusCode":400,"message":"id must be a valid int","error":"Bad Request"}
```

**Optional values.** A pointer to any of those types (`*int`, `*time.Time`)
stays `nil` when the value is missing, so "not sent" and "sent as zero" can
be told apart:

```go
type SearchInput struct {
	Limit *int       `query:"limit" validate:"omitempty,min=1,max=100"` // nil unless ?limit=... was sent
	Since *time.Time `query:"since"`
}
```

Validation rules on a pointer apply to the value it points to, and `nil`
passes, so optional inputs and partial (PATCH) bodies can be validated. Add
`required` to reject `nil`.

**Booleans** accept `1`, `t`, `true`, `0`, `f`, `false` and their upper-case
forms (`strconv.ParseBool`). `?debug` and `?debug=` count as absent, so the
field keeps its `default` (or `false`); `?debug=yes` is a `400`.

**Unexported fields** are never written. A `param`, `query`, `header` or
`validate` tag on one is a startup error.

**Repeated values.** `query` fields can be slices of any of those types
(`[]string`, `[]int`, `[]uuid.UUID`). A value that can't be converted fails
with `each value in id must be a valid int`.

Embedded structs without a `json` tag are flattened, so common fields can be
shared. This holds whether the embedded type is exported or not, matching
how `encoding/json` treats the body. Embed by value: an embedded pointer
can't carry `param`, `query` or `header` fields.

```go
type Pagination struct {
	Page  int `query:"page" default:"1" validate:"min=1"`
	Limit int `query:"limit" default:"20" validate:"max=100"`
}

type ListUsersInput struct {
	Pagination
	Role string `query:"role"`
}
```

## JSON bodies

If the struct has any field without a source tag, NexGo decodes the request
body as JSON into it:

```go
type UpdateUserInput struct {
	ID    int    `param:"id"`                                    // from the path
	Name  string `json:"name"  validate:"omitempty,min=2"`       // from the body
	Email string `json:"email" validate:"omitempty,email"`       // from the body
}
```

- The body is decoded first. Then every `param`, `query` and `header` field is reset and filled from its own source, so the body can never set them, even when the path, query or header is absent.
- A request with no body skips decoding. Use `required` to insist on fields.
- `Content-Type` must be `application/json`, a `+json` type, or absent, in any letter case. Anything else gets `415 Unsupported Media Type`.
- Malformed JSON gets `400` with `"invalid JSON body"`.
- Bodies over 4 MiB get `413`. Change the limit for the app with `nexgo.WithMaxBodySize(n)`, or for one route with `nexgo.BodyLimit(n)`.
- JSON keys must match the `json` names exactly (matching is case-sensitive). Unknown keys are ignored. NexGo has no strict-body option, but a codec can reject unknown keys, which then get `400` with `"invalid JSON body"`:

  ```go
  type strictJSON struct{}

  func (strictJSON) Encode(w io.Writer, v any) error {
  	return json.MarshalWrite(w, v, jsontext.AllowInvalidUTF8(true))
  }

  func (strictJSON) Decode(r io.Reader, v any) error {
  	return json.UnmarshalRead(r, v, json.RejectUnknownMembers(true))
  }

  // nexgo.Create(AppModule, nexgo.WithJSONCodec(strictJSON{}))
  ```

## Validation rules

Add a `validate` tag with comma-separated rules:

```go
type CreateUserDto struct {
	Name     string   `json:"name"     validate:"required,min=2,max=50"`
	Email    string   `json:"email"    validate:"required,email"`
	Website  string   `json:"website"  validate:"omitempty,url"`
	Role     string   `json:"role"     validate:"omitempty,oneof=admin editor viewer"`
	Age      int      `json:"age"      validate:"min=13,max=130"`
	Tags     []string `json:"tags"     validate:"max=10"`
	TeamID   string   `json:"teamId"   validate:"required,uuid"`
	Settings Settings `json:"settings"` // nested structs are validated too
}
```

| Rule | Strings | Numbers | Slices and maps | Pointers |
|---|---|---|---|---|
| `required` | not empty | not zero | not empty | not nil (other rules apply to the pointed-to value; `nil` passes them) |
| `omitempty` | skip the remaining rules when the value is empty or zero ||||
| `min=N` | at least N characters | ≥ N | at least N elements | |
| `max=N` | at most N characters | ≤ N | at most N elements | |
| `len=N` | exactly N characters | = N | exactly N elements | |
| `email` | valid email address | | | |
| `url` | absolute URL (scheme and host) | | | |
| `uuid` | UUID in `8-4-4-4-12` hex form | | | |
| `oneof=a b c` | one of the listed values | one of the listed values | | |

- String lengths count Unicode characters, not bytes.
- A misspelled rule, or a rule on a type it doesn't support, is a startup error, never a silent no-op.
- Nested structs, pointers to structs, and slices of structs or of struct pointers are validated recursively. `nil` elements are skipped (use `required` on the slice to insist on elements). `time.Time` and other `TextUnmarshaler` types are treated as single values.

## Validation errors

All failures are collected and returned together, in field order:

```json
{
  "statusCode": 400,
  "message": [
    "name must be longer than or equal to 2 characters",
    "email must be an email",
    "settings.theme must be one of the following values: light, dark",
    "items.0.quantity must not be less than 1"
  ],
  "error": "Bad Request"
}
```

Fields are named by their `json` tag (or `param`/`query`/`header` name, else
the Go field name). Nested fields use dotted paths, and slice elements use
their index.

| Rule | Message |
|---|---|
| `required` | `name should not be empty` |
| `min` (string) | `name must be longer than or equal to 2 characters` |
| `max` (string) | `name must be shorter than or equal to 50 characters` |
| `len` (string) | `code must be exactly 6 characters long` |
| `min` / `max` (number) | `age must not be less than 13` / `age must not be greater than 130` |
| `min` / `max` (slice) | `tags must contain at least 1 elements` / `tags must contain no more than 10 elements` |
| `email`, `url`, `uuid` | `email must be an email`, `website must be a URL address`, `teamId must be a UUID` |
| `oneof` | `role must be one of the following values: admin, editor, viewer` |

## Custom validation

For rules that involve several fields or outside logic, implement
`nexgo.Validatable` on the DTO. It runs after the tag rules pass:

```go
type DateRange struct {
	From time.Time `query:"from"`
	To   time.Time `query:"to"`
}

func (d DateRange) Validate() error {
	if d.To.Before(d.From) {
		return errors.New("to must not be before from")
	}
	return nil
}
```

A plain error becomes a `400` whose `message` is `[err.Error()]`. Return an
`*nexgo.HTTPError` to control the status and message yourself.

For checks that need dependencies (such as "is this email already taken?"),
use a [pipe](pipeline.md#pipes) or do the check in the service.

## Turning validation off

`nexgo.WithoutValidation()` disables `validate` tags application-wide.
`Validate()` methods still run.
