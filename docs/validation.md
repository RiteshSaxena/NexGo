# Request input and validation

Typed handlers receive their input as a struct (a DTO). Xenon fills it from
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

func (c *OrdersController) list(ctx *xenon.Ctx, in ListOrdersInput) ([]Order, error) { ... }

r.Get("/orgs/:orgId/orders", xenon.Handle(c.list))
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
A value that can't be converted is a [validation error](#validation-errors)
with rule `type`, sent with the validation status (`400` by default):

```json
{"statusCode":400,"message":["id must be a valid int"],"error":"Bad Request"}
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

If the struct has any field without a source tag, Xenon decodes the request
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
- A value of the wrong type (`{"title": 5}` for a string) is a validation error naming the field, with rule `type`: `title must be a string`. This works at any depth (`thumbnail.size must be an integer`) and inside `Optional`.
- Malformed JSON is a validation error with rule `json`, no field, and the message `invalid JSON body`.
- Bodies over 4 MiB get `413`. Change the limit for the app with `xenon.WithMaxBodySize(n)`, or for one route with `xenon.BodyLimit(n)`.
- JSON keys must match the `json` names exactly (matching is case-sensitive). Unknown keys are ignored unless the app uses `xenon.WithStrictBody()`, which rejects them with a [validation error](#validation-errors) naming the key (`items.0.colour is not an allowed field`, rule `unknown`). Decoding stops at the first unknown key, so only that one is reported. `WithStrictBody` needs the built-in JSON codec, or a custom codec with a `DecodeStrict` method (`xenon.StrictDecoder`).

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
| `datetime=layout` | parses with `time.Parse` and that layout (`datetime=2006-01-02` for a date) | | | |

- String lengths count Unicode characters, not bytes.
- Rules are split on commas, so a `datetime` layout can't contain one.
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
| `datetime` | `dueDate must be a date/time in the format 2006-01-02` |

### Custom messages

A `message` tag replaces the message of every rule on that field, used as
written:

```go
DueDate string `json:"dueDate" validate:"omitempty,datetime=2006-01-02" message:"Due date must use YYYY-MM-DD"`
```

A `message` tag on a field without `validate` rules is a startup error.

### The status code

Validation failures are `400` by default. Change it for the whole app:

```go
app, err := xenon.Create(AppModule, xenon.WithValidationStatus(http.StatusUnprocessableEntity))
```

This covers failed rules, values of the wrong type (in the body, or a
param, query or header that can't be converted), malformed JSON, unknown
keys under `WithStrictBody`, errors from `Validate()` methods, and any
`*xenon.ValidationError` your code returns. The OpenAPI document lists the
status next to `400`.

### Field details and your own error format

Each failure is a `xenon.FieldError`, collected in a
`*xenon.ValidationError`:

```go
type FieldError struct {
	Field   string // "items.0.qty": json, param, query or header names
	In      string // "path", "query", "header" or "body"
	Rule    string // "min", "required", "datetime", ... or one below
	Param   string // "1" for min=1; the expected type for "type"
	Message string // the text shown above, or the message tag
}
```

| Rule | When | Example message |
|---|---|---|
| `type` | wrong JSON type, or a param/query/header that can't be converted | `title must be a string`, `id must be a valid int` |
| `json` | malformed body (no `Field`) | `invalid JSON body` |
| `unknown` | body key matching no field, with `WithStrictBody` | `colour is not an allowed field` |
| `validate` | plain error from a `Validate()` method (no `Field`) | the error's text |

The default response only shows the messages. To send another format,
write an [exception filter](errors.md#exception-filters):

```go
type apiError struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

var ValidationFormat = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	var ve *xenon.ValidationError
	if !errors.As(err, &ve) {
		return err // not a validation error: let the next filter handle it
	}
	out := make([]apiError, len(ve.Errors))
	for i, f := range ve.Errors {
		out[i] = apiError{Field: f.Field, Message: f.Message}
	}
	return c.JSON(ve.Status, map[string]any{"errors": out})
})

// app.UseGlobalFilters(ValidationFormat)
```

`errors.As` also finds a `ValidationError` as an `*xenon.HTTPError` whose
`Message` is the list of messages, so filters written for `HTTPError` keep
working.

`In` lets a filter treat sources differently. For example, to answer a
malformed ID in the path with `404` instead of a validation error:

```go
var NotFoundForBadIDs = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	var ve *xenon.ValidationError
	if errors.As(err, &ve) && len(ve.Errors) == 1 && ve.Errors[0].In == "path" && ve.Errors[0].Rule == "type" {
		return xenon.NotFound("Resource was not found")
	}
	return err
})
```

## Custom validation

For rules that involve several fields or outside logic, implement
`xenon.Validatable` on the DTO. It runs after the tag rules pass:

```go
type DateRange struct {
	From time.Time `query:"from"`
	To   time.Time `query:"to"`
}

func (d DateRange) Validate() error {
	if d.To.Before(d.From) {
		return xenon.NewValidationError(xenon.FieldError{
			Field: "to", Rule: "after", Param: "from", Message: "to must not be before from",
		})
	}
	return nil
}
```

Return a `*xenon.ValidationError` to name the field. A plain error becomes
one with Rule `validate` and no field, so its `message` is `[err.Error()]`.
Either way it gets the app's validation status. Return an
`*xenon.HTTPError` to choose the status and message yourself.

A `ValidationError` returned from a handler or service gets the app's
validation status too, as long as it is returned as is. If you wrap it
(`fmt.Errorf("...: %w", ve)`), set its `Status` yourself.

## Partial updates: `Optional`

A pointer can't tell a key that was left out from one sent as `null`.
`xenon.Optional[T]` can:

```go
type UpdateTaskDto struct {
	Title      xenon.Optional[string] `json:"title"      validate:"min=1,max=200"`
	DueDate    xenon.Optional[string] `json:"dueDate"    validate:"datetime=2006-01-02"`
	AssigneeID xenon.Optional[int]    `json:"assigneeId" validate:"min=1"`
}

func (c *TasksController) update(ctx *xenon.Ctx, in UpdateTaskDto) (*Task, error) {
	switch {
	case !in.DueDate.Present: // left out: keep the current due date
	case in.DueDate.Null: // null: clear it
	default: // set it to in.DueDate.Value
	}
	// ...
}
```

| Body | `Present` | `Null` | `Value` |
|---|---|---|---|
| `{}` | false | false | zero |
| `{"dueDate":null}` | true | true | zero |
| `{"dueDate":"2026-01-05"}` | true | false | `"2026-01-05"` |

- **Validation:** rules apply to `Value` when one was sent. Left out and `null` pass them. `required` rejects both. Nested structs in `Value` are validated too.
- **Helpers:** `in.Title.Get()` returns the value and whether one was sent. `xenon.Some(v)` builds a present value.
- **Encoding:** a left-out or `null` `Optional` encodes as `null`, and with `omitzero` a left-out one is skipped.
- **OpenAPI:** the field is documented as its value's schema or `null`.
- **Limits:** `Optional` is for JSON body fields. On a `param`, `query` or `header` field it is a startup error; use a pointer there. It works with the built-in codec and any codec that calls `UnmarshalJSON`.


For checks that need dependencies (such as "is this email already taken?"),
use a [pipe](pipeline.md#pipes) or do the check in the service.

## Turning validation off

`xenon.WithoutValidation()` disables `validate` tags application-wide.
`Validate()` methods still run.
