// A small Xenon app. Run it with:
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

	"github.com/riteshsaxena/xenon"
	"github.com/riteshsaxena/xenon/examples/basic/config"
	"github.com/riteshsaxena/xenon/examples/basic/users"
)

type HealthController struct{}

func NewHealthController() *HealthController { return &HealthController{} }

func (h *HealthController) Routes(r *xenon.Router) {
	r.Get("/health", xenon.Respond(func(*xenon.Ctx) (map[string]string, error) {
		return map[string]string{"status": "ok"}, nil
	}))
}

// ResponseTime is a global interceptor.
type ResponseTime struct{}

func (ResponseTime) Intercept(c *xenon.Ctx, next xenon.CallHandler) (any, error) {
	start := time.Now()
	res, err := next(c)
	c.SetHeader("X-Response-Time", time.Since(start).String())
	return res, err
}

var AppModule = xenon.Module(xenon.ModuleOptions{
	Name:        "AppModule",
	Imports:     []*xenon.ModuleDef{config.Module, users.Module},
	Controllers: []any{NewHealthController},
})

func NewApp(opts ...xenon.Option) (*xenon.App, error) {
	opts = append([]xenon.Option{xenon.WithOpenAPI(xenon.OpenAPIOptions{
		Title:           "Xenon example",
		Version:         "1.0.0",
		SecuritySchemes: map[string]xenon.SecurityScheme{"bearer": xenon.BearerAuth("")},
	})}, opts...)
	app, err := xenon.Create(AppModule, opts...)
	if err != nil {
		return nil, err
	}
	app.SetGlobalPrefix("/api")
	app.Use(xenon.RequestID(), xenon.CORS(xenon.CORSOptions{}))
	app.UseGlobalInterceptors(ResponseTime{})
	return app, nil
}

func main() {
	app, err := NewApp()
	if err != nil {
		log.Fatal(err)
	}
	cfg := xenon.MustGet[*config.Config](app)
	app.Use(xenon.RequestLogger())
	if err := app.Listen(":" + strconv.Itoa(cfg.Port)); err != nil {
		log.Fatal(err)
	}
}
