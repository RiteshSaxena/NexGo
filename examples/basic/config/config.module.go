// Package config loads typed configuration from environment variables (and
// an optional .env file) and makes *Config injectable in every module.
package config

import "github.com/riteshsaxena/xenon"

type Config struct {
	Port int `env:"PORT" default:"3000" validate:"min=1,max=65535"`
	// Demo defaults; set real tokens in the environment or .env.
	AdminToken string `env:"ADMIN_TOKEN" default:"admin-secret" validate:"required,min=8"`
	UserToken  string `env:"USER_TOKEN" default:"user-secret" validate:"required,min=8"`
}

// Module is a global module: Create fails with a list of every missing or
// invalid variable if the configuration is wrong.
var Module = xenon.ConfigModule[Config](xenon.EnvFiles(".env"))
