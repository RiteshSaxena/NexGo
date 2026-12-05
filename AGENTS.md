# AGENTS.md

Guidance for AI coding agents working **on** NexGo, the framework itself.
To build an application **with** NexGo, use the skill in
[`skills/nexgo-app`](skills/nexgo-app/SKILL.md) instead.

## What NexGo is

A modular web framework for Go: modules with constructor dependency
injection, controllers, guards, interceptors, pipes, exception filters,
lifecycle hooks, typed input binding and validation, OpenAPI generation and
typed configuration. Its defining rule: **all reflection and wiring happen at
startup; the request path runs precompiled closures with no reflection and
as few allocations as possible.** Performance is a requirement, not a
nice-to-have.

Module path: `github.com/riteshsaxena/nexgo` (all lowercase, on purpose).
Go 1.27, standard library only (`encoding/json/v2`, `net/http`, `log/slog`).
No third-party dependencies; don't add any to the core module.

## Commands

```bash
gofmt -l .                                   # must print nothing
go vet ./...
go test -race -count=1 ./...                 # the full suite; always with -race
go test -run '^$' -bench . -benchmem -count 5 .
go test -run '^$' -fuzz '^FuzzBind$' -fuzztime 30s .     # also FuzzRouter, FuzzQueryScan, FuzzEnvValue
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs gofmt, vet,
race tests with coverage, 20s of each fuzz target, and every benchmark once.

## Where things live

| File | Responsibility |
|---|---|
| `app.go` | `App`, options, `Create`/`Init`, route compilation (`compileRoute`), enhancer resolution (`resolveAll`/`resolveOne`), dispatch, default error filter, `Listen`/`Serve`/shutdown |
| `container.go` | DI container: module registration, exports and visibility, provider resolution, cycle detection, `Override` checks, lifecycle tracking |
| `module.go` | `Module`, `ModuleOptions`, `Value`, `Provide`, `Token`, lifecycle hook interfaces |
| `routes.go` | `Router` (controller/group builder) and route options |
| `router.go` | Segment-trie router: zero-alloc lookup, params in a fixed array, map index for wide levels, `Allow` computation |
| `handler.go` | `Handle`/`Respond` typed endpoints, raw handler adaptation, result writing |
| `bind.go` | Binder compiled per input type: unsafe offset writes for `param`/`query`/`header`, JSON body decode |
| `validate.go` | Validator compiled per type: `validate` tag rules and messages |
| `ctx.go` | Pooled `Ctx`, query scanning, response helpers, response writer wrapper |
| `enhancers.go` | Guard/Interceptor/Pipe/Filter/Middleware types, `FromHTTP` adapter |
| `middleware.go` | Built-in `RequestLogger`, `RequestID`, `CORS` |
| `errors.go` | `HTTPError` and helpers |
| `config.go` | `LoadConfig`, `ConfigModule`, env files |
| `openapi.go` | OpenAPI 3.1 generation, schema mapping, docs page |
| `nexgotest/` | Fluent HTTP test helpers (separate package) |
| `examples/basic/` | Example app; its tests double as integration tests |
| `docs/` | User guides. The README links them all. |

## Invariants you must preserve

**Startup vs request time.**
- Anything that inspects types (`reflect.Type`, struct tags, constructors) belongs in `Create`/`Init` or a `compile*` function.
- Per-request code may only run precompiled closures, offsets and setters.
- If you add a `reflect` call to a request path, you need a benchmark showing it is free, or a very good reason.

**Measure hot-path changes.**
- For any change to `router.go`, `ctx.go`, `bind.go`, `validate.go`, `handler.go`, dispatch or `compileRoute`'s closures, run the benchmarks before and after with `-count 5`.
- Report ns/op, B/op and allocs/op. Don't regress allocations.
- `errors.As(err, &x)` makes `x` escape; keep such checks off the common path.
- Update the README and `docs/performance.md` tables only with numbers you measured.

**The pooled `Ctx`.**
- A `*Ctx` returns to the pool when the request ends. Nothing may touch it afterwards: no goroutines, closures or middleware that outlive the request.
- `FromHTTP` gives the wrapped handler its own `Ctx` for this reason, and never pools an abandoned one.

**Unsafe binding.**
- The binder writes through `unsafe.Pointer` at field offsets.
- Zero a field with `reflect.NewAt(t, p).Elem().SetZero()`, never with raw memory clearing, so GC write barriers stay intact for pointer-containing types.
- Keep `FuzzBind` green.

**Fail loudly at startup.**
- Misconfiguration must be an error from `Create`/`Init`, or a panic for setup misuse. It must never be a silent no-op.
- Examples: unknown validate rules, `Override` of an unregistered type, config after `Init`, unknown OpenAPI security schemes, `CORS` credentials with wildcard origins.

**`encoding/json/v2` differs from v1.** Most bugs here came from forgetting this.
- `omitempty` omits values that *encode* as empty (`""`, `null`, `[]`, `{}`). It does **not** omit `false` or `0`; use `omitzero` for those, and for pointers to empty slices that must still appear.
- Key matching is case-sensitive, and unknown keys are ignored.
- Map keys are unsorted: use `json.Deterministic(true)` where output must be stable (the OpenAPI document).
- Encoding invalid UTF-8 fails unless `jsontext.AllowInvalidUTF8(true)` is set (the default codec sets it).
- `time.Duration` has no default JSON representation.
- Unnamed embedded structs are inlined, and nil slices encode as `[]`.

**Request input safety.**
- Fields tagged `param`, `query` or `header` are only ever filled from their own source.
- After a JSON body decode they are zeroed and re-bound, so a body can never set them. Keep it that way.

## Tests

- **Every bug fix gets a regression test** that fails without the fix. Put it in `regress_test.go`, with a `// ---` comment saying what must hold.
- **New features** go in `features_test.go`, or a file named after the feature (`config_test.go`, `openapi_test.go`).
- **Internal test helpers** (package `nexgo`):
  - `mustApp(t, root, opts...)`: a quiet app
  - `call(t, h, method, path, body) (code, body)`
  - `serveReq(h, req) *httptest.ResponseRecorder`
  - `ctrlFunc(func(r *Router){...})`: an inline controller
  - `quiet`: silent options
  - `NewDB`/`NewRepo`/`NewService`: sample providers
- **Inputs that crashed a fuzzer** are saved under `testdata/fuzz/`. Commit them; plain `go test` replays them.
- **Compare against `net/url`, `net/http` or `encoding/json`** wherever NexGo reimplements their behavior for speed. `FuzzQueryScan` does this for query parsing.

## Documentation

- **Every user-visible change** updates the relevant guide in `docs/`, plus the `Unreleased` section of `CHANGELOG.md`. Mark anything breaking under "Breaking changes".
- **Code in docs must compile and behave as described.** When you change an example, check it in a scratch module: a `go.mod` with `replace github.com/riteshsaxena/nexgo => <repo path>`.
- **Every exported identifier has a doc comment.** `go doc -all` is the API reference.
- **Describe NexGo on its own terms.** In docs, code comments, error messages and commit messages, don't position it by comparison with frameworks from other languages.

## Git and releases

- **Published tags are immutable,** and pushed history is never rewritten. Ship fixes as new versions.
- **Pre-1.0 semver:** breaking changes bump the minor version (v0.2.0); fixes and additions alone bump the patch version.
- **Don't commit, push or tag** unless the maintainer asks. Never `--force` a shared branch.
- Use the `nexgo-release` skill when preparing a release.

## Skills in this repo

| Skill | For |
|---|---|
| [`skills/nexgo-app`](skills/nexgo-app/SKILL.md) | Building applications with NexGo (shipped to users) |
| [`.claude/skills/nexgo-change`](.claude/skills/nexgo-change/SKILL.md) | Making a change to the framework: checklist, tests, perf, docs |
| [`.claude/skills/nexgo-release`](.claude/skills/nexgo-release/SKILL.md) | Cutting a release |
