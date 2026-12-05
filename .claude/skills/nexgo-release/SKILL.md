---
name: nexgo-release
description: Prepare and cut a NexGo release - pick the version, finalize CHANGELOG.md, verify, tag and push. Use when the maintainer asks to release, tag, publish or bump the version of NexGo.
---

# Releasing NexGo

Releases are git tags on `main` (`vX.Y.Z`). The Go module proxy serves them
to users. **A pushed tag is permanent.** Never move, delete or re-push a
published tag, and never rewrite pushed history. Mistakes are fixed by
releasing a new version.

## 1. Choose the version

```bash
git fetch --tags && git tag --sort=-v:refname | head -5
```

Pre-1.0 rules:
- Anything under "Breaking changes" in `CHANGELOG.md`, or any removed or changed exported API, bumps the **minor** version (v0.2.0 → v0.3.0).
- Only fixes, additions and performance work bump the **patch** version (v0.2.0 → v0.2.1).

To double-check the API, compare `go doc -short .` output against the
previous tag (`git stash; git checkout <tag>; go doc -short . > /tmp/old.txt; git checkout -; git stash pop`).
Any removed or changed line is breaking.

## 2. Finalize the changelog

- Rename `## Unreleased` to `## vX.Y.Z (YYYY-MM-DD)` and add a fresh, empty `## Unreleased` above it.
- Make sure every entry describes user-visible behavior, and that breaking changes say what to change in user code.

## 3. Verify on a clean tree

```bash
git status --short              # must be empty apart from the changelog edit
gofmt -l .
go vet ./...
go test -race -count=1 ./...
go test -run '^$' -fuzz '^FuzzBind$' -fuzztime 30s .
go test -run '^$' -fuzz '^FuzzRouter$' -fuzztime 30s .
go test -run '^$' -fuzz '^FuzzQueryScan$' -fuzztime 30s .
go test -run '^$' -fuzz '^FuzzEnvValue$' -fuzztime 30s .
go test -run '^$' -bench . -benchmem -count 5 .
go mod tidy && git diff --exit-code go.mod   # no stray dependencies
```

- **Benchmarks:** compare against the README table. Investigate a regression before releasing.
- **Docs and skill:** check that docs and `skills/nexgo-app` cover everything in the changelog.

## 4. Commit, tag, push (only with the maintainer's go-ahead)

- **Ask first.** Show the maintainer the version, the changelog section, and the test and benchmark summary, and get an explicit yes for each of committing, tagging and pushing.

```bash
git add CHANGELOG.md
git commit -m "Release vX.Y.Z"
git tag -a vX.Y.Z -m "vX.Y.Z"
git push origin main
git push origin vX.Y.Z
```

- **Never push with `--force`.** If `git push origin main` is rejected, stop and ask.

## 5. Confirm

```bash
GOPROXY=https://proxy.golang.org GOFLAGS=-mod=mod go list -m github.com/riteshsaxena/nexgo@vX.Y.Z
```

The proxy can take a few minutes to pick up a new tag. Once it resolves,
the release is live. If CI on the tag fails, fix forward with a patch
release, not by moving the tag.
