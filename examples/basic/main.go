// A small NexGo app. Run it with:
//
//	go run ./examples/basic
//	curl localhost:3000/api/users
//	curl -X POST localhost:3000/api/users -H 'Authorization: Bearer admin-secret' \
//	     -H 'Content-Type: application/json' -d '{"name":"Grace","email":"grace@example.com"}'
package main

import (
	"log"
	"os"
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

func AppModule(cfg config.Config) *nexgo.ModuleDef {
	return nexgo.Module(nexgo.ModuleOptions{
		Name:        "AppModule",
		Imports:     []*nexgo.ModuleDef{config.ForRoot(cfg), users.Module},
		Controllers: []any{NewHealthController},
	})
}

func NewApp(cfg config.Config, opts ...nexgo.Option) (*nexgo.App, error) {
	app, err := nexgo.Create(AppModule(cfg), opts...)
	if err != nil {
		return nil, err
	}
	app.SetGlobalPrefix("/api")
	app.Use(nexgo.RequestID(), nexgo.CORS(nexgo.CORSOptions{}))
	app.UseGlobalInterceptors(ResponseTime{})
	return app, nil
}

func main() {
	cfg := config.Config{Port: env("PORT", "3000"), AdminToken: "admin-secret", UserToken: "user-secret"}
	app, err := NewApp(cfg)
	if err != nil {
		log.Fatal(err)
	}
	app.Use(nexgo.RequestLogger())
	if err := app.Listen(":" + cfg.Port); err != nil {
		log.Fatal(err)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
