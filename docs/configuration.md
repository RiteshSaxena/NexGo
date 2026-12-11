# Configuration

Describe your configuration as a struct and NexGo loads it from environment
variables, converting and validating each value with the same rules as
request input.

```go
type Config struct {
	Port        int           `env:"PORT" default:"3000" validate:"min=1,max=65535"`
	DatabaseURL string        `env:"DATABASE_URL" validate:"required,url"`
	Debug       bool          `env:"DEBUG"`
	Origins     []string      `env:"CORS_ORIGINS"`  // comma-separated
	Timeout     time.Duration `env:"TIMEOUT" default:"5s"`
	MaxConns    *int          `env:"MAX_CONNS"`     // nil when unset
	DB          DBConfig      `envPrefix:"DB_"`     // DB_HOST, DB_PORT, ...
}

type DBConfig struct {
	Host string `env:"HOST" default:"localhost"`
	Port int    `env:"PORT" default:"5432"`
}
```

## As a module

`nexgo.ConfigModule[T]` is a global module that loads `T` once during
`Create` and makes `*T` injectable everywhere. Create it once and keep it
in a variable:

```go
var ConfigModule = nexgo.ConfigModule[Config](nexgo.EnvFiles(".env"))

var AppModule = nexgo.Module(nexgo.ModuleOptions{
	Imports: []*nexgo.ModuleDef{ConfigModule, users.Module},
})

func NewUsersRepository(cfg *Config) (*UsersRepository, error) { ... }
```

Each call to `nexgo.ConfigModule` makes a separate module that loads its
own copy. Calling it inline in two places makes `*Config` ambiguous, and
`Create` fails asking you to use one variable.

If anything is missing or invalid, `Create` fails and lists every problem
at once:

```
nexgo: invalid configuration:
  PORT must be a valid int
  DATABASE_URL should not be empty
  DB_PORT must not be less than 1
```

Messages name the variable, never its value, so secrets don't end up in
logs.

## Directly

```go
cfg, err := nexgo.LoadConfig[Config]()
```

`err` is a `*nexgo.ConfigError` whose `Problems` field lists each message.

## Tags

| Tag | |
|---|---|
| `env:"NAME"` | The variable to read. Fields without `env` are left alone. |
| `default:"value"` | Used when the variable is unset or empty. A default that doesn't convert to the field's type, or that breaks the field's own `validate` rules, is a programming error: `LoadConfig` returns it before reading anything. |
| `validate:"..."` | Any [validation rule](validation.md#validation-rules). |
| `message:"..."` | Replaces the message of the field's rules: `message:"Set DATABASE_URL to a postgres:// URL"`. |
| `envPrefix:"DB_"` | On a nested struct field: prefixes its fields' names. Embedded structs are read too, whether their type is exported or not. Sections behind a pointer, slice, array or map (`DB *DBConfig`, `Servers []Section`) and unexported fields holding `env` tags are startup errors, since they would never be loaded. |

Supported types are the same as for query parameters: strings, booleans,
numbers, `time.Duration` (`"5s"`, `"1h30m"`), any `encoding.TextUnmarshaler`
(such as `time.Time` or a UUID type), pointers to these (left `nil` when
unset), and slices of these, written as a comma-separated list.

## Options

| Option | |
|---|---|
| `nexgo.EnvPrefix("APP_")` | Prefixes every name: `env:"PORT"` reads `APP_PORT`. |
| `nexgo.EnvFiles(".env", ...)` | Also reads `KEY=VALUE` files. The real environment wins over files, and earlier files win over later ones. Missing files are skipped. `#` comment lines, `export `, single or double quotes and trailing comments (`KEY=value # note`, and `KEY= # note` is empty; a `#` needs whitespace before it, and is kept inside quotes) are supported. |
| `nexgo.ConfigLookup(fn)` | Replaces `os.LookupEnv`, to read from another store. |

## In tests

Replace the loaded configuration with a fixed value, so tests don't depend
on the environment:

```go
app, err := nexgo.Create(AppModule, nexgo.Override(&Config{Port: 3000, DatabaseURL: "postgres://test"}))
```

Or test the loading itself with `t.Setenv` or `ConfigLookup`.
