# Controllers and routing

Controllers declare HTTP routes. A controller is any type with a
`Routes(*xenon.Router)` method, created by a constructor listed in a module's
`Controllers`.

```go
type UsersController struct{ users *UsersService }

func NewUsersController(users *UsersService) *UsersController {
	return &UsersController{users: users}
}

func (c *UsersController) Routes(r *xenon.Router) {
	r.Prefix("/users")
	r.Get("/", xenon.Handle(c.findAll))
	r.Get("/:id", xenon.Handle(c.findOne))
	r.Post("/", xenon.Handle(c.create))
	r.Patch("/:id", xenon.Handle(c.update))
	r.Delete("/:id", xenon.Handle(c.remove), xenon.HTTPCode(204))
}
```

`Routes` runs once, when the app initializes. Everything it declares is
compiled into the router up front.

## Registering routes

| Method | Registers |
|---|---|
| `r.Get`, `r.Post`, `r.Put`, `r.Patch`, `r.Delete`, `r.Head`, `r.Options` | one HTTP method |
| `r.All(path, h)` | every supported method |
| `r.Handle(method, path, h)` | any supported method by name |

Each takes `(path string, handler any, opts ...xenon.RouteOption)`.

## Path patterns

| Pattern | Matches | Value |
|---|---|---|
| `/users` | `/users`, `/users/` | |
| `/users/:id` | `/users/42` | `c.Param("id") == "42"` |
| `/orgs/:org/repos/:repo` | `/orgs/acme/repos/api` | two params |
| `/files/*path` | `/files/a/b/c.txt`, `/files/` | `c.Param("path") == "a/b/c.txt"` |
| `/files/:name` | `/files/a%2Fb.txt` | `c.Param("name") == "a/b.txt"` |

- **Matching priority:** static segments win over `:params`, which win over `*wildcards`. `/users/me` and `/users/:id` can coexist, and `/users/me` matches the static route.
- **Wildcards** must be the last segment. A bare `*` is named `"*"`.
- **Trailing slashes** are ignored: `/users/` matches `/users`.
- **Conflicts** are startup errors: two routes using different param names at the same position (`/users/:id` and `/users/:name/posts`), duplicate routes, or more than 16 params in one route.
- **Encoded slashes** (`%2F`) stay inside their segment, so a `:param` can hold a value containing `/`. Param values are unescaped.
- **HEAD** requests fall back to the GET route when no HEAD route exists.
- **OPTIONS** requests to a path with no `OPTIONS` route get `204` with an `Allow` header. Register an `OPTIONS` route, or CORS middleware, to answer them differently.
- **Unmatched paths** return `404` with `"Cannot GET /path"`. A path that exists under other methods returns `405` with an `Allow` header. `Allow` includes `HEAD` wherever `GET` is allowed, and `OPTIONS`.

## Prefixes and groups

`r.Prefix` sets the controller's base path. `app.SetGlobalPrefix("/api")`
adds a prefix in front of every controller.

`r.Group` creates a sub-router that inherits the parent's prefix, middleware,
guards, interceptors, pipes, filters and metadata, and can add its own:

```go
func (c *UsersController) Routes(r *xenon.Router) {
	r.Prefix("/users")
	r.Get("/", xenon.Handle(c.findAll)) // public

	r.Group("", func(admin *xenon.Router) {
		admin.UseGuards(NewAuthGuard, AdminOnly)
		admin.Post("/", xenon.Handle(c.create))
		admin.Delete("/:id", xenon.Handle(c.remove))
	})

	r.Group("/:id/posts", func(posts *xenon.Router) {
		posts.Get("/", xenon.Handle(c.listPosts)) // GET /users/:id/posts
	})
}
```

Controller and group settings (`Prefix`, `Use`, `UseGuards`,
`UseInterceptors`, `UsePipes`, `UseFilters`, `SetMeta`) apply to every route
in that controller or group, no matter whether they are called before or
after the routes are declared.

## Route options

Options passed after the handler apply to that route only:

| Option | Effect |
|---|---|
| `xenon.HTTPCode(code)` | Success status. Default: `201` for POST, `200` otherwise. |
| `xenon.Header(name, value)` | Static response header. |
| `xenon.BodyLimit(n)` | Maximum request body size for this route, replacing `WithMaxBodySize`. `0` or less removes the limit. |
| `xenon.Guards(...)` | Route guards ([pipeline](pipeline.md#guards)). |
| `xenon.Interceptors(...)` | Route interceptors. |
| `xenon.Pipes(...)` | Route pipes. |
| `xenon.Filters(...)` | Route exception filters ([errors](errors.md)). |
| `xenon.Middlewares(...)` | Route middleware. |
| `xenon.Meta(key, value)` | Metadata readable with `c.Meta(key)`. |
| `xenon.Compose(opts...)` | Bundles several options into one. |

Build your own options from these:

```go
func Roles(roles ...string) xenon.RouteOption { return xenon.Meta("roles", roles) }

func AdminEndpoint() xenon.RouteOption {
	return xenon.Compose(Roles("admin"), xenon.Guards(NewAuthGuard, RolesGuard))
}

r.Delete("/:id", xenon.Handle(c.remove), AdminEndpoint(), xenon.HTTPCode(204))
```

## Handler types

### Typed handlers (recommended)

```go
// With input: In is bound from the request and validated first.
func (c *UsersController) findOne(ctx *xenon.Ctx, in UserIDParam) (User, error)
r.Get("/:id", xenon.Handle(c.findOne))

// Without input.
func (c *UsersController) findAll(ctx *xenon.Ctx) ([]User, error)
r.Get("/", xenon.Respond(c.findAll))
```

`In` must be a struct. [Request input and validation](validation.md)
explains how its fields are filled. Return a value to send it. Return an
error to send an error response instead.

### Raw handlers

When you want full control over the response:

```go
r.Get("/download/:name", func(c *xenon.Ctx) error {
	f, err := os.Open(filepath.Join(dir, filepath.Base(c.Param("name"))))
	if err != nil {
		return xenon.NotFound("file not found")
	}
	defer f.Close()
	c.SetHeader("Content-Type", "application/octet-stream")
	_, err = io.Copy(c.Response(), f)
	return err
})
```

### Standard library handlers

`http.Handler` and `func(http.ResponseWriter, *http.Request)` values work
too, so existing handlers can be mounted directly. They still pass through
the route's guards, interceptors and filters.

```go
r.Get("/metrics", promhttp.Handler())
```

## Responses

What a typed handler returns decides the response:

| Returned value | Response |
|---|---|
| a struct, slice, map, number… | JSON, `Content-Type: application/json; charset=utf-8` |
| `string` | `text/plain; charset=utf-8` |
| `[]byte` | `application/octet-stream` |
| a type implementing `xenon.Responder` | whatever its `Respond(c, status)` writes |
| `nil` (nil interface) | status code only, empty body |
| anything, with status `204` or `304` | status code only, empty body |
| anything, after the handler already wrote a response | nothing more is written |

JSON is encoded with `encoding/json/v2`. Nil slices encode as `[]`, nil maps
as `{}`, and map keys are not sorted. Switch encoders with
`xenon.WithJSONCodec` (see [The application](application.md#options)).

### Custom responses with `Responder`

```go
type CSV struct{ Rows [][]string }

func (r CSV) Respond(c *xenon.Ctx, status int) error {
	c.SetHeader("Content-Type", "text/csv")
	c.Response().WriteHeader(status)
	return csv.NewWriter(c.Response()).WriteAll(r.Rows)
}

func (c *ReportsController) export(ctx *xenon.Ctx) (CSV, error) { ... }
```

## The `Ctx`

Every handler, guard, interceptor, pipe and filter receives a `*xenon.Ctx`.

| Request | |
|---|---|
| `c.Request` | the `*http.Request` |
| `c.Context()` | the request's `context.Context`, cancelled if the client disconnects |
| `c.Method()`, `c.Path()` | method and URL path |
| `c.Param(name)` | path parameter |
| `c.Query(name)`, `c.QueryValues()` | query string |
| `c.Header(name)` | request header |
| `c.Bind(&v)` | decode the JSON body into `v` |
| `c.RoutePath()` | the matched pattern, such as `/users/:id` (useful for metrics labels) |

| Response | |
|---|---|
| `c.JSON(status, v)` | JSON response |
| `c.Text(status, s)` | plain text |
| `c.Blob(status, contentType, b)` | raw bytes |
| `c.NoContent(status)` | status only |
| `c.Redirect(status, url)` | redirect |
| `c.SetHeader(name, value)` | set a response header |
| `c.Response()` | the `http.ResponseWriter`. It implements `http.Hijacker` and `io.ReaderFrom` when the server's writer does, and works with `http.ResponseController` for flushing, hijacking and deadlines |
| `c.Written()`, `c.StatusCode()` | whether a response has started, and its status |

| Request-scoped data | |
|---|---|
| `c.Set(key, v)`, `c.Get(key)` | store a value for the rest of the request, such as the authenticated user |
| `xenon.Local[T](c, key)` | typed `Get` |
| `c.Meta(key)` | route metadata from `xenon.Meta` / `SetMeta` |

> **Ctx values are reused across requests.** Don't keep a `*xenon.Ctx`
> after the handler returns, and don't use it from a goroutine that outlives
> the handler. Copy the values you need first.
