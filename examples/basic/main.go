// A small NexGo app. Run it with:
//
//	go run ./examples/basic
//	curl localhost:3000/api/users
//	open http://localhost:3000/docs    # interactive API docs
//	curl -X POST localhost:3000/api/users -H 'Authorization: Bearer admin-secret' \
//	     -H 'Content-Type: application/json' -d '{"name":"Grace","email":"grace@example.com"}'
package main

import (
	"log"
	"strconv"
	"time"

	"github.com/riteshsaxena/nexgo"
	"github.com/riteshsaxena/nexgo/examples/basic/config"
	"github.com/riteshsaxena/nexgo/examples/basic/users"
)

type HealthController struct{}

func NewHealthController() *HealthController { return &HealthController{} }

func (h *HealthController) Routes(r *nexgo.Router) {
	r.Get("/health", nexgo.Respond(func(*nexgo.Ctx) (map[string]string, error) {
		return map[string]string{"status": "ok"}, nil
	}))
}

// ResponseTime is a global interceptor.
type ResponseTime struct{}

func (ResponseTime) Intercept(c *nexgo.Ctx, next nexgo.CallHandler) (any, error) {
	start := time.Now()
	res, err := next(c)
	c.SetHeader("X-Response-Time", time.Since(start).String())
	return res, err
}

var AppModule = nexgo.Module(nexgo.ModuleOptions{
	Name:        "AppModule",
	Imports:     []*nexgo.ModuleDef{config.Module, users.Module},
	Controllers: []any{NewHealthController},
})

func NewApp(opts ...nexgo.Option) (*nexgo.App, error) {
	opts = append([]nexgo.Option{nexgo.WithOpenAPI(nexgo.OpenAPIOptions{
		Title:           "NexGo example",
		Version:         "1.0.0",
		SecuritySchemes: map[string]nexgo.SecurityScheme{"bearer": nexgo.BearerAuth("")},
	})}, opts...)
	app, err := nexgo.Create(AppModule, opts...)
	if err != nil {
		return nil, err
	}
	app.SetGlobalPrefix("/api")
	app.Use(nexgo.RequestID(), nexgo.CORS(nexgo.CORSOptions{}))
	app.UseGlobalInterceptors(ResponseTime{})
	return app, nil
}

func main() {
	app, err := NewApp()
	if err != nil {
		log.Fatal(err)
	}
	cfg := nexgo.MustGet[*config.Config](app)
	app.Use(nexgo.RequestLogger())
	if err := app.Listen(":" + strconv.Itoa(cfg.Port)); err != nil {
		log.Fatal(err)
	}
}
