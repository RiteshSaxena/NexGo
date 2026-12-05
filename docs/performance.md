# Performance

NexGo's structure (modules, injection, guards, interceptors, validation)
costs almost nothing per request. All of that work happens at startup.

## Benchmarks

Each benchmark runs the full NexGo pipeline (routing, a controller with
injected dependencies, input binding, validation, exception handling and
serialization) and compares it with a bare `net/http.ServeMux` handler doing
the same work by hand.

| Benchmark | ns/op | B/op | allocs/op |
|---|---:|---:|---:|
| NexGo static route | 82 | 0 | 0 |
| `net/http` ServeMux static route | 139 | 20 | 2 |
| NexGo `:id` param → typed input → JSON | 332 | 56 | 3 |
| `net/http` ServeMux `{id}` → JSON | 358 | 56 | 3 |
| NexGo JSON body → bind → validate → JSON | 700 | 184 | 6 |
| NexGo query + header binding (`*int`, `[]string`) → JSON | 593 | 128 | 4 |
| Router lookup (4 segments, 2 params) | 52 | 0 | 0 |
| Router lookup, 300 sibling routes | 34 | 0 | 0 |

Go 1.27, Apple Silicon. Reproduce with:

```bash
go test -run '^$' -bench . -benchmem
```

Numbers vary by machine. Compare the rows with each other rather than
reading them as absolute figures.

## How NexGo stays fast

**Wiring happens once.** `Create` resolves the whole dependency graph with
reflection, then never again. Handlers close over plain Go values: there is
no container lookup, no per-request scope, and no reflection when a request
arrives.

**Pipelines are precompiled.** For every route, NexGo composes middleware,
guards, interceptors, binding, validation and the handler into a single
chain of closures during `Init`. Executing a layer is one function call.

**The router doesn't allocate.** Routes live in a segment trie. Matching
walks the path in place, and parameters are stored in a fixed-size array
inside the request context. A level with many static siblings (hundreds of
`/v1/<resource>` routes, say) is indexed by a map, so lookups stay flat as
the API grows.

**Contexts are pooled.** `*nexgo.Ctx`, including its parameter storage and
request-scoped values, is reused across requests through a `sync.Pool`.

**Binding and validation are compiled per type.** At startup each input
struct is analysed once into a list of field offsets and converters or
checks. At request time, values are written into the struct's memory and
checked directly, with no reflection and no allocations for scalar fields.
Validating nested structs and slices of them allocates nothing when the
input is valid; field paths for messages (`items.3.qty`) are built only when
a rule fails. Header names are canonicalised at startup, so a tag written as
`header:"x-request-id"` is as fast as `header:"X-Request-Id"`.

**Query strings aren't parsed into maps.** When the raw query has no escape
sequences, `c.Query` and query binding scan it in place. Only escaped
queries are parsed with `net/url`.

**Static headers are prepared at startup.** `nexgo.Header` values are
canonicalized once, and common values such as the JSON `Content-Type` are
shared rather than allocated per response.

**JSON uses `encoding/json/v2`** with pooled buffers, and the codec can be
replaced. Responses larger than 2 KiB are sent with a `Content-Length`
instead of chunked encoding.

**It's still `net/http`.** No custom HTTP parser, so HTTP/2, TLS, timeouts
and the standard middleware ecosystem behave exactly as Go developers expect.

## Where the remaining allocations come from

For a typed JSON route, the few allocations per request are:

- the input struct, when it is decoded from a body (the decoder needs a pointer to it),
- optional (`*int`) and slice (`[]string`) inputs, which need their own memory,
- the handler's result being stored as an `any` until it is serialized,
- the JSON encoder's own internals.

Handlers that write responses directly (`c.Text`, `c.Blob`) can run with zero
allocations.

## Guidelines

- **Prefer native middleware to `nexgo.FromHTTP`.** The adapter allocates per request. That's fine for occasional use, but noticeable on hot paths.
- **Keep guards and interceptors cheap.** They run on every request they apply to. Do expensive setup in the constructor.
- **Make shared values goroutine-safe.** Providers and enhancers are singletons used by concurrent requests.
- **Don't retain `*nexgo.Ctx`.** It returns to the pool when the handler returns. Copy what goroutines need.
- **Use `c.Set` / `nexgo.Local` for per-request data** such as the current user. It is a small slice inside the pooled context, with no map allocation.
- **Consider a faster JSON codec** if serialization dominates your profiles (`nexgo.WithJSONCodec`).
- **Profile your own code first.** In most services, database calls and business logic dominate request time. Run `net/http/pprof` on a separate, internal port so profiling endpoints are never exposed publicly.

## Design trade-offs

NexGo deliberately does **not** support request-scoped providers, meaning
dependencies constructed anew for each request. They require a dependency
container on the hot path, which costs allocations and lookups on every
request. Pass per-request data explicitly or through `c.Set` instead:

```go
// In a guard or middleware:
c.Set("tenant", tenant)

// In a handler:
tenant, _ := nexgo.Local[*Tenant](ctx, "tenant")
return c.orders.ListForTenant(ctx.Context(), tenant.ID)
```
