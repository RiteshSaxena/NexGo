// Package config is a dynamic, global module: ForRoot builds it from a value,
// and Global makes *Config injectable in every module without importing it.
package config

import "github.com/riteshsaxena/nexgo"

type Config struct {
	Port       string
	AdminToken string
	UserToken  string
}

// ForRoot returns a module that makes *Config injectable everywhere.
func ForRoot(cfg Config) *nexgo.ModuleDef {
	return nexgo.Module(nexgo.ModuleOptions{
		Name:      "ConfigModule",
		Global:    true,
		Providers: []any{nexgo.Value(&cfg)},
		Exports:   []any{nexgo.Token[*Config]()},
	})
}
