---
name: nexgo-change
description: Checklist for changing the NexGo framework itself (this repository) - fixing a bug, adding a feature or option, or touching the router, binder, validator, DI container, OpenAPI generator or request pipeline. Use before editing any non-test .go file in the repo root, and again before reporting the work as done.
---

# Changing NexGo

Read [AGENTS.md](../../../AGENTS.md) first for the file map and invariants.
Then work through this checklist.

## 1. Classify the change

- **Request path?** The router, `ctx.go`, `bind.go`, `validate.go`, `handler.go`, `dispatch`/`serve`, the closures built in `compileRoute`, or the built-in middleware. If yes, take benchmark numbers **before** editing:

  ```bash
  go test -run '^$' -bench . -benchmem -count 5 . | tee /tmp/nexgo-before.txt
  ```

- **Startup only?** The container, `compile*` functions, OpenAPI, config, route options. Correctness matters most, and speed is secondary.
- **Public API?** A new exported identifier, a changed signature, or a change in behavior. Decide whether it breaks existing code, because that sets the next version.

## 2. Bugs: reproduce first

- Write a failing test in `regress_test.go`, under a `// --- <what must hold>` comment.
- Run it and watch it fail **for the reason you expect**: `go test -run TestName -count=1 .`
- Fix the bug, then run the test again.
- For races, run `go test -race -count=20 -run TestName .`. Make the race deterministic if you can, for example by forcing the bad ordering with channels or sleeps inside the test.

## 3. Implement

- **No reflection per request.** Compute everything at startup and capture it in closures.
- **Misconfiguration fails at startup.** Use an error from `Create`/`Init`, or a panic for setup misuse such as calling config methods after `Init`. Never ignore it silently.
- **Error messages start with `nexgo:`**, name the thing at fault (type, field, route, option), and suggest a fix.
- **`encoding/json/v2` traps:**
  - `omitzero` for bools and numbers, and for pointers to empty slices that must still appear
  - `json.Deterministic(true)` for stable output
  - case-sensitive keys
- **Zeroing through `unsafe`** goes via `reflect.NewAt(t, p).Elem().SetZero()`.
- **Never touch a `*Ctx`** after its request ends, including from goroutines started by middleware.
- **Doc comments:** every exported identifier gets one, in plain sentences, with a short example for anything non-obvious.

## 4. Test

- **Features:** add tests in `features_test.go` or a file named after the feature. Use `mustApp`, `call`, `serveReq` and `ctrlFunc`.
- **Untrusted input:** if the change parses it (paths, query strings, headers, bodies, env files), extend or add a fuzz target. If NexGo reimplements a standard library behavior for speed, compare against the standard library, as `FuzzQueryScan` does.
- **Run everything:**

  ```bash
  gofmt -l .                      # must print nothing
  go vet ./...
  go test -race -count=1 ./...
  go test -run '^$' -fuzz '^FuzzBind$' -fuzztime 20s .    # plus FuzzRouter / FuzzQueryScan / FuzzEnvValue if relevant
  ```

- **Fuzz crashes:** if a fuzzer finds one, keep the saved input under `testdata/fuzz/`, fix the bug, and add an explicit regression test as well.

## 5. Performance (request-path changes)

```bash
go test -run '^$' -bench . -benchmem -count 5 . | tee /tmp/nexgo-after.txt
```

- **Compare medians** of ns/op, B/op and allocs/op against the "before" numbers.
- **Allocations must not go up** without a stated reason. If they do, profile:

  ```bash
  go test -run '^$' -bench <Name> -benchmem -memprofile /tmp/mem.out -o /tmp/nexgo.test .
  go tool pprof -sample_index=alloc_objects -top /tmp/nexgo.test /tmp/mem.out
  ```

- **Common culprits:**
  - `errors.As` targets escaping
  - closures capturing loop variables
  - `fmt` on the hot path
  - interface conversions of non-pointer values
  - `url.Values` parsing
- **Docs tables:** if the benchmark table in `README.md` / `docs/performance.md` changes meaningfully, update both with measured medians.

## 6. Document

- **Guides:** update the guide in `docs/` that covers the behavior (see the index in `docs/README.md`).
- **Changelog:** add an entry under `## Unreleased` in `CHANGELOG.md`, in the right section (Added, Changed, Fixed, Performance, Breaking changes).
- **New or changed doc examples:** compile them in a scratch module (outside the repo):

  ```bash
  mkdir -p /tmp/doccheck && cd /tmp/doccheck
  go mod init doccheck
  go mod edit -require github.com/riteshsaxena/nexgo@v0.0.0 -replace github.com/riteshsaxena/nexgo=<repo path>
  # paste the example into main.go or a _test.go, then: go vet ./... && go test ./...
  ```

- **The example app:** if the feature is something apps commonly use, show it in `examples/basic` and cover it in that app's tests.
- **The user skill:** if user-facing API changed, update `skills/nexgo-app/` (SKILL.md and reference/) so agents building apps learn it.
- **Wording:** describe NexGo on its own terms, without comparing it to frameworks from other languages.

## 7. Report

Tell the maintainer:
- what changed and why
- the test results, with commands
- before/after benchmark numbers for request-path changes
- any breaking change

Don't commit, push or tag unless asked.
