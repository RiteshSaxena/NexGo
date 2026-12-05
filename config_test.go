package nexgo

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type dbConfig struct {
	Host string `env:"HOST" default:"localhost"`
	Port int    `env:"PORT" default:"5432" validate:"min=1,max=65535"`
}

type appConfig struct {
	Port     int           `env:"PORT" default:"3000" validate:"min=1,max=65535"`
	URL      string        `env:"DATABASE_URL" validate:"required,url"`
	Debug    bool          `env:"DEBUG"`
	Origins  []string      `env:"CORS_ORIGINS"`
	IDs      []int         `env:"IDS"`
	Timeout  time.Duration `env:"TIMEOUT" default:"5s"`
	MaxConns *int          `env:"MAX_CONNS"`
	Mode     string        `env:"MODE" validate:"omitempty,oneof=dev prod"`
	DB       dbConfig      `envPrefix:"DB_"`
	Ignored  string
}

func mapLookup(m map[string]string) ConfigOption {
	return ConfigLookup(func(k string) (string, bool) { v, ok := m[k]; return v, ok })
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig[appConfig](mapLookup(map[string]string{
		"DATABASE_URL": "postgres://db:5432/app", "DEBUG": "true", "CORS_ORIGINS": "https://a.com, https://b.com",
		"IDS": "1,2", "DB_HOST": "db", "MODE": "",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 3000 || !cfg.Debug || cfg.Timeout != 5*time.Second || cfg.MaxConns != nil || cfg.DB.Host != "db" || cfg.DB.Port != 5432 ||
		!slices.Equal(cfg.Origins, []string{"https://a.com", "https://b.com"}) || !slices.Equal(cfg.IDs, []int{1, 2}) {
		t.Fatalf("%+v", cfg)
	}

	_, err = LoadConfig[appConfig](mapLookup(map[string]string{
		"PORT": "http", "DB_PORT": "0", "TIMEOUT": "soon", "IDS": "1,x", "MODE": "test", "DATABASE_URL": "",
	}))
	var ce *ConfigError
	if !errors.As(err, &ce) {
		t.Fatalf("got %v", err)
	}
	want := []string{
		"PORT must be a valid int",
		"DATABASE_URL should not be empty",
		"DATABASE_URL must be a URL address",
		"IDS must be a valid comma-separated list of int",
		"TIMEOUT must be a valid time.Duration",
		"MODE must be one of the following values: dev, prod",
		"DB_PORT must not be less than 1",
	}
	if !slices.Equal(ce.Problems, want) {
		t.Fatalf("problems:\n%s", strings.Join(ce.Problems, "\n"))
	}
}

func TestLoadConfigPrefixAndEnvFiles(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	os.WriteFile(envFile, []byte("# local settings\nexport APP_DATABASE_URL=\"postgres://file/app\"\nAPP_PORT=4000\nAPP_DEBUG='true'\n"), 0o600)
	cfg, err := LoadConfig[appConfig](EnvPrefix("APP_"), EnvFiles(filepath.Join(dir, "missing.env"), envFile),
		mapLookup(map[string]string{"APP_PORT": "5000"}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Port != 5000 || cfg.URL != "postgres://file/app" || !cfg.Debug || cfg.DB.Host != "localhost" {
		t.Fatalf("%+v", cfg) // the real environment wins over the file
	}

	os.WriteFile(envFile, []byte("NOT A PAIR\n"), 0o600)
	if _, err := LoadConfig[appConfig](EnvFiles(envFile)); err == nil || !strings.Contains(err.Error(), ".env:1") {
		t.Fatalf("got %v", err)
	}
}

func TestConfigModule(t *testing.T) {
	t.Setenv("CFGTEST_DATABASE_URL", "postgres://db/app")
	var got *appConfig
	feature := Module(ModuleOptions{Providers: []any{func(c *appConfig) *DB { got = c; return &DB{} }}})
	if _, err := Create(Module(ModuleOptions{Imports: []*ModuleDef{ConfigModule[appConfig](EnvPrefix("CFGTEST_")), feature}}), quiet...); err != nil {
		t.Fatal(err)
	}
	if got == nil || got.URL != "postgres://db/app" {
		t.Fatalf("got %+v", got)
	}
	_, err := Create(Module(ModuleOptions{Imports: []*ModuleDef{ConfigModule[appConfig](EnvPrefix("NOPE_"))}}), quiet...)
	if err == nil || !strings.Contains(err.Error(), "NOPE_DATABASE_URL should not be empty") {
		t.Fatalf("got %v", err)
	}
}
