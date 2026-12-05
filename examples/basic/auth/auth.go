// Package auth shows DI-aware guards and a custom route option built on metadata.
package auth

import (
	"slices"
	"strings"

	"github.com/riteshsaxena/nexgo"
	"github.com/riteshsaxena/nexgo/examples/basic/config"
)

type Principal struct {
	Role string
}

// AuthGuard gets *config.Config injected through its constructor.
type AuthGuard struct {
	cfg *config.Config
}

func NewAuthGuard(cfg *config.Config) *AuthGuard { return &AuthGuard{cfg: cfg} }

// OpenAPISecurity documents every route this guard protects as requiring the
// "bearer" scheme.
func (g *AuthGuard) OpenAPISecurity() string { return "bearer" }

func (g *AuthGuard) CanActivate(c *nexgo.Ctx) (bool, error) {
	token, ok := strings.CutPrefix(c.Header("Authorization"), "Bearer ")
	if !ok {
		return false, nexgo.Unauthorized("missing bearer token")
	}
	switch token {
	case g.cfg.AdminToken:
		c.Set("user", &Principal{Role: "admin"})
	case g.cfg.UserToken:
		c.Set("user", &Principal{Role: "user"})
	default:
		return false, nexgo.Unauthorized("invalid token")
	}
	return true, nil
}

// Roles is a custom route option: r.Post("/", h, auth.Roles("admin")).
func Roles(roles ...string) nexgo.RouteOption { return nexgo.Meta("roles", roles) }

// RolesGuard reads the metadata set by Roles.
var RolesGuard = nexgo.GuardFunc(func(c *nexgo.Ctx) (bool, error) {
	required, _ := c.Meta("roles").([]string)
	if len(required) == 0 {
		return true, nil
	}
	p, ok := nexgo.Local[*Principal](c, "user")
	return ok && slices.Contains(required, p.Role), nil
})
