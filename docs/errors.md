# Error handling

Return errors from handlers, guards, interceptors, pipes and middleware. Don't
write error responses by hand. Exception filters turn every error into a
consistent response.

## `HTTPError`

`*xenon.HTTPError` is an error with an HTTP status:

```go
func (s *UsersService) FindOne(ctx context.Context, id int) (User, error) {
	u, ok, err := s.repo.Get(ctx, id)
	if err != nil {
		return User{}, err // unexpected: becomes a 500, details are logged
	}
	if !ok {
		return User{}, xenon.NotFound("user not found")
	}
	return u, nil
}
```

```json
{"statusCode":404,"message":"user not found","error":"Not Found"}
```

| Helper | Status |
|---|---|
| `xenon.BadRequest(msg)` | 400 |
| `xenon.Unauthorized(msg)` | 401 |
| `xenon.Forbidden(msg)` | 403 |
| `xenon.NotFound(msg)` | 404 |
| `xenon.Conflict(msg)` | 409 |
| `xenon.UnprocessableEntity(msg)` | 422 |
| `xenon.TooManyRequests(msg)` | 429 |
| `xenon.InternalServerError(msg)` | 500 |
| `xenon.NewHTTPError(status, message)` | any |

- An empty message defaults to the standard status text.
- `message` can be any JSON-encodable value. Validation errors use a `[]string`.
- `err.WithCause(cause)` attaches an underlying error. It shows up in logs and through `errors.Unwrap`, but is never sent to the client:

```go
return xenon.BadRequest("invalid date range").WithCause(err)
```

`HTTPError` is found with `errors.As`, so wrapping it with
`fmt.Errorf("...: %w", httpErr)` keeps its status.

## `ValidationError`

Validation failures are a `*xenon.ValidationError`: a status and one
`xenon.FieldError` (field, rule, parameter, message) per failure. Return one
yourself for checks the tags can't express:

```go
return xenon.NewValidationError(xenon.FieldError{Field: "email", Rule: "unique", Message: "email is already taken"})
```

It is sent like an `HTTPError` whose message is the list of messages, with
the app's validation status (`400`, or what `xenon.WithValidationStatus`
sets). `errors.As` finds it as both a `*xenon.ValidationError` and an
`*xenon.HTTPError`. See [Validation errors](validation.md#validation-errors)
for a filter that sends your own format.

## The default response

After all filters have had their turn, the default filter writes the error:

| Error | Response | Logged |
|---|---|---|
| `*xenon.HTTPError` with status < 500 | its status and message | no |
| `*xenon.HTTPError` with status ≥ 500 | its status and message | yes |
| any other error | `500 {"message":"Internal server error"}` | yes, with the full error |

The body always has this shape:

```json
{"statusCode": 500, "message": "Internal server error", "error": "Internal Server Error"}
```

Internal error details are never sent to clients. If the response has
already been started, for example a stream that fails halfway, nothing more
is written. The error is still logged as above.

## Errors Xenon produces

| Situation | Status | `message` |
|---|---|---|
| No route matches | 404 | `Cannot GET /path` |
| Path exists, method doesn't | 405 | `Method Not Allowed` (plus an `Allow` header) |
| `OPTIONS` on a path with no `OPTIONS` route | 204 | no body (`Allow` header lists the methods) |
| Guard returned `false` | 403 | `Forbidden resource` |
| Path/query/header value can't be converted, or a body value has the wrong type | 400, or the `WithValidationStatus` status | `["id must be a valid int"]`, `["title must be a string"]` |
| Validation failed, or an unknown body key under `WithStrictBody` | 400, or the `WithValidationStatus` status | list of messages |
| Malformed JSON body | 400, or the `WithValidationStatus` status | `["invalid JSON body"]` |
| Body has the wrong `Content-Type` | 415 | `Content-Type must be application/json` |
| Body larger than the limit | 413 | `Request Entity Too Large` (also when a raw handler returns the `*http.MaxBytesError` from reading `c.Request.Body`) |
| Panic | 500 | `Internal server error` |

## Exception filters

A filter intercepts errors before the default response:

```go
type ExceptionFilter interface {
	Catch(c *xenon.Ctx, err error) error
}
```

- Write a response and return `nil` to mark the error handled.
- Return an error (the same one or a different one) to pass it to the next filter.

Filters run from the most specific to the most general: route filters, then
group filters, then controller filters, then global filters, and finally the
default filter. Like guards, filters can be instances, plain
`func(*xenon.Ctx, error) error` functions, or constructors with injected
dependencies.

### Translate domain errors

Keep services free of HTTP concerns and map their errors in one place:

```go
var ErrNotFound = errors.New("not found")

var DomainErrors = xenon.FilterFunc(func(c *xenon.Ctx, err error) error {
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, sql.ErrNoRows):
		return xenon.NotFound("resource not found")
	case errors.Is(err, context.DeadlineExceeded):
		return xenon.NewHTTPError(http.StatusGatewayTimeout, "")
	}
	return err
})

app.UseGlobalFilters(DomainErrors)
```

This filter returns a new `HTTPError` rather than writing a response, so the
default filter formats it.

### Use your own error format

```go
type ProblemDetails struct{}

func (ProblemDetails) Catch(c *xenon.Ctx, err error) error {
	status, detail := http.StatusInternalServerError, "unexpected error"
	var he *xenon.HTTPError
	if errors.As(err, &he) {
		status, detail = he.Status, fmt.Sprint(he.Message)
	} else {
		slog.Error("unhandled error", "err", err, "path", c.Path())
	}
	body, _ := json.Marshal(map[string]any{
		"type":   "about:blank",
		"title":  http.StatusText(status),
		"status": status,
		"detail": detail,
	})
	return c.Blob(status, "application/problem+json", body)
}
```

`c.JSON` always sends `application/json`. For another content type, encode
the body yourself and send it with `c.Blob`, as above.

### Report errors

```go
func NewErrorReporter(r *reporting.Client) *ErrorReporter { return &ErrorReporter{r} }

func (f *ErrorReporter) Catch(c *xenon.Ctx, err error) error {
	var he *xenon.HTTPError
	if !errors.As(err, &he) || he.Status >= 500 {
		f.r.Capture(c.Context(), err)
	}
	return err // keep the normal response
}
```

## Panics

A panic anywhere in the pipeline is recovered. Xenon logs it with a stack
trace and turns it into an error (`panic: <value>`) that goes through the
same filters as a returned error: route, group, controller, global, then the
default filter, which responds with a `500`. A panic in global middleware
reaches the global filters. `http.ErrAbortHandler` is re-raised so
`net/http` can abort the connection as intended.
