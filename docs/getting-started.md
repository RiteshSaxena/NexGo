# Getting started

This guide builds a small task API: one module, one service, one controller,
validated input, and a test.

## Requirements

- Go 1.27 or newer (Xenon uses the standard library's `encoding/json/v2`).

## Create a project

```bash
mkdir tasks && cd tasks
go mod init example.com/tasks
go get github.com/riteshsaxena/xenon
```

## The building blocks

A Xenon app is a tree of **modules**. Each module lists:

- **providers**: constructors for services, repositories, clients and so on. Xenon calls each constructor once and passes the results to whatever needs them.
- **controllers**: constructors for types that declare HTTP routes.
- **imports** and **exports**: what the module uses from other modules, and what it shares with them.

You never call constructors yourself. You list them, and Xenon works out the
order from their parameter types.

## Project layout

Organize code by feature, one package per feature:

```text
tasks/
├── main.go
└── tasks/
    ├── tasks.dto.go
    ├── tasks.service.go
    ├── tasks.controller.go
    └── tasks.module.go
```

## 1. Define the data and input types

```go
// tasks/tasks.dto.go
package tasks

type Task struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Done  bool   `json:"done"`
}

// CreateTaskDto is read from the JSON body and validated before your handler runs.
type CreateTaskDto struct {
	Title string `json:"title" validate:"required,max=200"`
}

// TaskIDParam reads :id from the path and converts it to an int.
type TaskIDParam struct {
	ID int `param:"id" validate:"min=1"`
}
```

## 2. Write a service

Services hold business logic. A provider is any function that returns a
value (optionally with an `error`).

```go
// tasks/tasks.service.go
package tasks

import (
	"sync"

	"github.com/riteshsaxena/xenon"
)

type TasksService struct {
	mu    sync.Mutex
	tasks []Task
}

func NewTasksService() *TasksService { return &TasksService{} }

func (s *TasksService) List() []Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Task(nil), s.tasks...)
}

func (s *TasksService) Create(title string) Task {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := Task{ID: len(s.tasks) + 1, Title: title}
	s.tasks = append(s.tasks, t)
	return t
}

func (s *TasksService) Get(id int) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.ID == id {
			return t, nil
		}
	}
	return Task{}, xenon.NotFound("task not found")
}
```

Providers are singletons shared by every request, so they must be safe for
concurrent use. Here that is the mutex.

## 3. Write a controller

A controller is any type with a `Routes(*xenon.Router)` method. Its
constructor parameters are injected.

```go
// tasks/tasks.controller.go
package tasks

import "github.com/riteshsaxena/xenon"

type TasksController struct {
	tasks *TasksService
}

func NewTasksController(tasks *TasksService) *TasksController {
	return &TasksController{tasks: tasks}
}

func (c *TasksController) Routes(r *xenon.Router) {
	r.Prefix("/tasks")
	r.Get("/", xenon.Respond(c.list))
	r.Get("/:id", xenon.Handle(c.get))
	r.Post("/", xenon.Handle(c.create)) // POST responds 201 by default
}

func (c *TasksController) list(ctx *xenon.Ctx) ([]Task, error) {
	return c.tasks.List(), nil
}

func (c *TasksController) get(ctx *xenon.Ctx, p TaskIDParam) (Task, error) {
	return c.tasks.Get(p.ID)
}

func (c *TasksController) create(ctx *xenon.Ctx, dto CreateTaskDto) (Task, error) {
	return c.tasks.Create(dto.Title), nil
}
```

- `xenon.Respond(fn)` is for handlers with no input: `func(*xenon.Ctx) (T, error)`.
- `xenon.Handle(fn)` is for handlers with an input struct: `func(*xenon.Ctx, In) (T, error)`.
- The returned value is sent as JSON. A returned error is turned into an error response (see [Error handling](errors.md)).

## 4. Declare the module

```go
// tasks/tasks.module.go
package tasks

import "github.com/riteshsaxena/xenon"

var Module = xenon.Module(xenon.ModuleOptions{
	Name:        "TasksModule",
	Controllers: []any{NewTasksController},
	Providers:   []any{NewTasksService},
})
```

## 5. Start the app

```go
// main.go
package main

import (
	"log"

	"github.com/riteshsaxena/xenon"
	"example.com/tasks/tasks"
)

var AppModule = xenon.Module(xenon.ModuleOptions{
	Name:    "AppModule",
	Imports: []*xenon.ModuleDef{tasks.Module},
})

func main() {
	app, err := xenon.Create(AppModule)
	if err != nil {
		log.Fatal(err)
	}
	app.SetGlobalPrefix("/api")
	app.Use(xenon.RequestLogger())

	log.Fatal(app.Listen(":3000"))
}
```

```console
$ go run .
INFO Mapped route method=GET path=/api/tasks controller=*tasks.TasksController
INFO Mapped route method=GET path=/api/tasks/:id controller=*tasks.TasksController
INFO Mapped route method=POST path=/api/tasks controller=*tasks.TasksController
INFO Xenon application successfully started addr=[::]:3000
```

## 6. Try it

```console
$ curl -X POST localhost:3000/api/tasks -H 'Content-Type: application/json' -d '{"title":"Write docs"}'
{"id":1,"title":"Write docs","done":false}

$ curl localhost:3000/api/tasks/1
{"id":1,"title":"Write docs","done":false}

$ curl -X POST localhost:3000/api/tasks -H 'Content-Type: application/json' -d '{}'
{"statusCode":400,"message":["title should not be empty"],"error":"Bad Request"}

$ curl localhost:3000/api/tasks/abc
{"statusCode":400,"message":["id must be a valid int"],"error":"Bad Request"}
```

Press Ctrl-C to stop. Xenon finishes in-flight requests and runs shutdown
hooks before exiting.

## 7. Test it

`*xenon.App` is an `http.Handler`, so tests need no running server:

```go
// main_test.go
package main

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/riteshsaxena/xenon"
)

func TestCreateTask(t *testing.T) {
	app, err := xenon.Create(AppModule, xenon.WithQuietRoutes())
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/tasks", strings.NewReader(`{"title":"Test"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	if rec.Code != 201 {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
}
```

The [Testing](testing.md) guide covers replacing dependencies with fakes.

## Next steps

- [Modules and providers](modules.md): sharing services between modules, interfaces, configuration.
- [Controllers and routing](controllers.md): path patterns, groups, other handler types.
- [Request pipeline](pipeline.md): authentication with guards, interceptors, middleware.
