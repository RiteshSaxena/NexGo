# OpenAPI and API docs

NexGo generates an OpenAPI 3.1 document from your routes without
annotations. Typed handlers already tell it each route's path, input fields,
validation rules, result type and status code, so the spec stays in sync
with the code by construction.

```go
app, err := nexgo.Create(AppModule, nexgo.WithOpenAPI(nexgo.OpenAPIOptions{
	Title:   "Users API",
	Version: "1.0.0",
}))
```

This serves:

- `GET /openapi.json`: the OpenAPI 3.1 document.
- `GET /docs`: interactive docs (Swagger UI) where you can try requests.

The document is generated once, during `Init`, and served as prepared
bytes. Requests to other routes are unaffected.

## What gets documented

For a route like

```go
type CreateUserInput struct {
	OrgID string `param:"org"`
	Name  string `json:"name"  validate:"required,min=2,max=50"`
	Email string `json:"email" validate:"required,email"`
	Role  string `json:"role"  validate:"omitempty,oneof=admin user"`
}

r.Post("/orgs/:org/users", nexgo.Handle(c.create)) // returns (User, error)
```

NexGo documents:

| From | In the spec |
|---|---|
| `/orgs/:org/users` | path `/orgs/{org}/users` |
| `param`, `query`, `header` fields | parameters, with their types. Path parameters are required. |
| fields without a source tag | the JSON request body, as a schema named after the struct |
| `validate:"required"` | `required` (on the property, query parameter or header) |
| `min`, `max`, `len` | `minLength`/`maxLength` on strings, `minimum`/`maximum` on numbers, `minItems`/`maxItems` on slices |
| `email`, `url`, `uuid` | `format: email`, `uri`, `uuid` |
| `oneof=a b` | `enum` |
| `default:"20"` | `default` |
| `doc:"..."` | `description` |
| the result type | the success response schema. `string` is `text/plain`, `[]byte` is `application/octet-stream`. Named string types and pointers (`*string`) are sent and documented as JSON. |
| the success status | `201` for POST, `200` otherwise, or `HTTPCode` |
| a typed input | a `400` response with the error schema, plus the `WithValidationStatus` status (such as `422`) when it differs |
| an `Optional[T]` field | `T`'s schema or `null` (not nullable when `required`) |
| any guard | a `403` response |
| the controller name | a tag: `UsersController` becomes `Users` |

Schemas follow `encoding/json/v2`: field names come from `json` tags (or
the Go field name), `json:"-"` fields are skipped, unnamed embedded structs
are inlined, `,string` numbers are strings, and `time.Time` is a
`date-time` string. Named structs become reusable components, and recursive
types are supported.

Raw handlers (`func(*nexgo.Ctx) error`) are documented with their path,
path parameters and status, but no schemas, because NexGo can't see what
they read or write.

## Route options

All optional; they refine what NexGo infers.

| Option | |
|---|---|
| `nexgo.Summary(s)` | One-line summary. |
| `nexgo.Description(s)` | Longer description (Markdown). |
| `nexgo.Tags(t...)` | Tags. `r.Tags(...)` sets them for a controller or group. |
| `nexgo.OperationID(id)` | Operation ID for client generators. Default: method and path, such as `getUsersById`. |
| `nexgo.Returns(status, body)` | An additional response. `nexgo.Returns(404, nexgo.ErrorBody{})` uses the standard error schema; pass `nil` for no body. |
| `nexgo.Deprecated()` | Marks the operation deprecated. |
| `nexgo.Hidden()` | Leaves the route out of the document. |
| `nexgo.Security(names...)` | Security schemes the route requires. With no names, the route is public. `r.Security(...)` sets them for a controller or group. |

```go
r.Get("/:id", nexgo.Handle(c.findOne),
	nexgo.Summary("Get a user"),
	nexgo.Returns(404, nexgo.ErrorBody{}),
)
```

## Security

Declare schemes in the options, then let guards document themselves: a
guard with an `OpenAPISecurity() string` method marks every route it
protects as requiring that scheme.

```go
nexgo.WithOpenAPI(nexgo.OpenAPIOptions{
	SecuritySchemes: map[string]nexgo.SecurityScheme{
		"bearer": nexgo.BearerAuth("JWT"),
		"apiKey": nexgo.APIKeyAuth("header", "X-API-Key"),
	},
})

func (g *AuthGuard) OpenAPISecurity() string { return "bearer" }
```

`OpenAPIOptions.Security` sets a requirement for every operation instead.
A route's `nexgo.Security(...)` replaces both. Naming a scheme that isn't
declared is an `Init` error, so typos don't produce a broken document.

## Options

| Field | Default | |
|---|---|---|
| `Title`, `Version`, `Description` | `API`, `0.0.0` | Document info. |
| `Servers` | | Base URLs, such as `https://api.example.com`. |
| `SpecPath` | `/openapi.json` | Where the JSON is served. `-` disables. |
| `DocsPath` | `/docs` | Where the docs page is served. `-` disables. |
| `DocsScriptURL`, `DocsStyleURL` | Swagger UI 5.36.0 from jsDelivr, with Subresource Integrity | Serve your own copy for offline use or a strict Content-Security-Policy. Custom URLs are loaded without an integrity check. |
| `SecuritySchemes`, `Security` | | See above. |

`SpecPath` and `DocsPath` are used exactly as given: the global prefix is
not added. They go through global middleware, guards, interceptors and
filters like any other route, so a global auth guard protects them too.
Set `SpecPath`/`DocsPath` to `-` or use your own middleware if you need
them public while the API is private.

## Writing the spec to a file

`app.OpenAPI()` returns the document, with or without `WithOpenAPI`, and
can be called from an `OnApplicationBootstrap` hook. Use it
to commit the spec, feed a client generator, or check in CI that it
changed only when intended:

```go
if len(os.Args) > 1 && os.Args[1] == "openapi" {
	spec, err := app.OpenAPI()
	if err != nil {
		log.Fatal(err)
	}
	os.Stdout.Write(spec)
	return
}
```

The output is deterministic, so diffs are meaningful.
