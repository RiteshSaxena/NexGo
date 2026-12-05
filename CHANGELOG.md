# Changelog

## Unreleased

### Breaking changes

- `CORS` panics when `AllowCredentials` is set without an explicit `Origins`
  list. Previously it reflected any request origin with credentials allowed,
  which let any site make credentialed requests.
- `SetGlobalPrefix`, `Use` and the `UseGlobal...` methods panic when called
  after `Init` (or `Listen`, `Serve`, or the first request). Previously such
  calls were silently ignored.

### Fixed

- Guards, interceptors, pipes and filters given as constructors are built
  once per declaration. Two closures from the same factory
  (`RoleGuard("admin")`, `RoleGuard("user")`) no longer share one instance.
- Global enhancers given as constructors are resolved once, in the root
  module, instead of once per controller module.
- Constructor-built enhancers receive `OnModuleInit`.
- A JSON body can no longer set fields tagged `param`, `query` or `header`,
  even when that source is absent from the request.
- `FromHTTP` no longer lets a handler that outlives its middleware (for
  example under `http.TimeoutHandler`) use a pooled `Ctx` belonging to a
  later request.
- Panics now reach route, group and controller filters, not only global
  ones. Panics in global middleware are recovered.
- `Serve`/`Listen` return only after shutdown hooks have finished, also when
  `Close` is called from elsewhere or the server fails.
- A failed `Create` runs shutdown hooks on the providers it already built.
- The body size limit applies to every route, including handlers that read
  `c.Request.Body` directly. Returning the resulting `*http.MaxBytesError`
  produces a `413`.
- The response writer exposes `http.Hijacker` and `io.ReaderFrom` when the
  server's writer does.
- Error responses are no longer dropped when the message contains invalid
  UTF-8 (such as a 404 for a malformed path). Invalid bytes are replaced
  with U+FFFD, and a failing custom codec falls back to a plain JSON error.

### Added

- `BodyLimit(n)` route option to override `WithMaxBodySize` per route.
- Optional inputs: pointer fields (`*int`, `*time.Time`) tagged `param`,
  `query` or `header` stay `nil` when the value is missing.
- Query slices of any scalar or `TextUnmarshaler` type (`[]int`,
  `[]uuid.UUID`), not only `[]string`.
- Validation recurses into slices of struct pointers (`[]*Item`).
- Automatic `204` replies to `OPTIONS` with an `Allow` header. `Allow` now
  lists `HEAD` wherever `GET` is allowed, and `OPTIONS`.
- Encoded slashes (`%2F`) stay inside a path segment, and param values are
  unescaped.
- Fuzz tests for the router, the binder and query parsing, and a CI workflow.

### Performance

- Map-indexed lookup for routing levels with many static siblings.
- Query values are scanned in place instead of being parsed into a map.
  Query binding with a slice field went from 9 allocations to 4.
- The JSON `Content-Type` and static route headers are prepared once.
  Typed JSON routes save one allocation per request.
- Responses over 2 KiB carry a `Content-Length`.

## v0.1.0

First release.
