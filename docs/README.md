# NexGo documentation

New to NexGo? Start with **[Getting started](getting-started.md)**.

## Guides

1. [Getting started](getting-started.md): install, build a first app, project layout, a first test.
2. [Modules and providers](modules.md): dependency injection, exports, global and dynamic modules, interfaces, lifecycle hooks.
3. [Controllers and routing](controllers.md): routes, path patterns, groups, route options, handler types, responses, the `Ctx`.
4. [Request input and validation](validation.md): binding from path, query, headers and JSON, validation rules and error messages.
5. [Request pipeline](pipeline.md): middleware, guards, interceptors, pipes, route metadata, execution order.
6. [Error handling](errors.md): `HTTPError`, the default error response, exception filters, panics.
7. [The application](application.md): options, global setup, serving, TLS, graceful shutdown, logging.
8. [Testing](testing.md): HTTP tests, replacing dependencies, testing modules in isolation.
9. [Performance](performance.md): benchmarks, how NexGo stays fast, guidelines.

## Example

[`examples/basic`](../examples/basic) is a complete application showing a
global configuration module, interface-bound repositories, an auth guard
with injected dependencies, role checks via route metadata, validated input,
a global interceptor, and tests that replace dependencies.

## API reference

Every exported identifier has a doc comment:

```bash
go doc -all github.com/riteshsaxena/nexgo
```
