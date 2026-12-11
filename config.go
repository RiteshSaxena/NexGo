package xenon

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"unsafe"
)

// Typed configuration from environment variables, reusing the binder's value
// converters and the validator's rules:
//
//	type AppConfig struct {
//		Port        int           `env:"PORT" default:"3000" validate:"min=1,max=65535"`
//		DatabaseURL string        `env:"DATABASE_URL" validate:"required,url"`
//		Debug       bool          `env:"DEBUG"`
//		Origins     []string      `env:"CORS_ORIGINS"` // comma-separated
//		Timeout     time.Duration `env:"TIMEOUT" default:"5s"`
//		DB          DBConfig      `envPrefix:"DB_"`    // DB_HOST, DB_PORT, ...
//	}
//
//	cfg, err := xenon.LoadConfig[AppConfig]()

// ConfigOption configures LoadConfig and ConfigModule.
type ConfigOption func(*configLoader)

type configLoader struct {
	prefix string
	files  []string
	lookup func(string) (string, bool)
}

// EnvPrefix prepends prefix to every variable name: with EnvPrefix("APP_"),
// `env:"PORT"` reads APP_PORT.
func EnvPrefix(prefix string) ConfigOption {
	return func(l *configLoader) { l.prefix = prefix }
}

// EnvFiles also reads KEY=VALUE lines from the given files (such as ".env").
// Real environment variables win over files, and earlier files win over later
// ones. Missing files are skipped, so a local .env can be optional.
func EnvFiles(paths ...string) ConfigOption {
	return func(l *configLoader) { l.files = append(l.files, paths...) }
}

// ConfigLookup replaces os.LookupEnv as the source of values, for tests or
// other stores.
func ConfigLookup(lookup func(name string) (string, bool)) ConfigOption {
	return func(l *configLoader) { l.lookup = lookup }
}

// LoadConfig builds a T from environment variables. Fields are read from
// their `env` tag, fall back to `default`, and are checked against `validate`
// rules. Nested structs are walked, with an optional `envPrefix` tag.
// Slices are comma-separated. Every problem is reported at once, naming the
// variable but never its value.
func LoadConfig[T any](opts ...ConfigOption) (*T, error) {
	l := configLoader{lookup: os.LookupEnv}
	for _, o := range opts {
		o(&l)
	}
	lookup, err := l.source()
	if err != nil {
		return nil, err
	}
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("xenon: LoadConfig: %s is not a struct", t)
	}
	var fields []configField
	if err := walkConfig(t, 0, l.prefix, &fields); err != nil {
		return nil, err
	}
	cfg := new(T)
	p := unsafe.Pointer(cfg)
	var problems []string
	for _, f := range fields {
		fp := unsafe.Add(p, f.offset)
		raw, ok := lookup(f.name)
		if !ok || raw == "" {
			raw = f.def
		}
		if raw != "" {
			if err := f.set(fp, raw); err != nil {
				problems = append(problems, fmt.Sprintf("%s must be a valid %s", f.name, f.kind))
				continue
			}
		}
		if f.omitempty && f.isZero(fp) {
			continue
		}
		for _, r := range f.rules {
			if !r.check(fp) {
				problems = append(problems, r.msg)
			}
		}
	}
	if len(problems) > 0 {
		return nil, &ConfigError{Problems: problems}
	}
	return cfg, nil
}

// ConfigModule returns a global module that loads T once during Create and
// makes *T injectable everywhere. Create fails if the configuration is
// invalid.
//
//	var AppModule = xenon.Module(xenon.ModuleOptions{
//		Imports: []*xenon.ModuleDef{xenon.ConfigModule[AppConfig](xenon.EnvFiles(".env"))},
//	})
func ConfigModule[T any](opts ...ConfigOption) *ModuleDef {
	return Module(ModuleOptions{
		Name:      "ConfigModule[" + reflect.TypeFor[T]().String() + "]",
		Global:    true,
		Providers: []any{func() (*T, error) { return LoadConfig[T](opts...) }},
		Exports:   []any{Token[*T]()},
	})
}

// ConfigError lists every missing or invalid configuration value.
type ConfigError struct {
	Problems []string
}

// Error lists every problem, one per line.
func (e *ConfigError) Error() string {
	return "xenon: invalid configuration:\n  " + strings.Join(e.Problems, "\n  ")
}

type configField struct {
	name      string
	def       string
	kind      string
	offset    uintptr
	set       func(unsafe.Pointer, string) error
	omitempty bool
	isZero    check
	rules     []fieldRule
}

func walkConfig(t reflect.Type, base uintptr, prefix string, out *[]configField) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, tagged := f.Tag.Lookup("env")
		if !tagged && f.Type.Kind() == reflect.Struct && !isOpaqueStruct(f.Type) && (f.IsExported() || f.Anonymous) {
			if err := walkConfig(f.Type, base+f.Offset, prefix+f.Tag.Get("envPrefix"), out); err != nil {
				return err
			}
			continue
		}
		if !f.IsExported() {
			if tagged && name != "-" {
				return unexportedTag(t, f, "env")
			}
			if inner := configSection(f.Type); inner != nil && hasEnvTags(inner, map[reflect.Type]bool{}) {
				return fmt.Errorf("xenon: config field %s.%s is unexported, so the env tags inside it have no effect; export the field", t, f.Name)
			}
			continue
		}
		if !tagged {
			// Plain struct sections were walked above. A struct with env tags
			// behind a pointer, slice, array or map would never be loaded.
			if inner := configSection(f.Type); inner != nil && hasEnvTags(inner, map[reflect.Type]bool{}) {
				if f.Type.Kind() == reflect.Pointer {
					return fmt.Errorf("xenon: config field %s.%s: %s holds env tags, but pointer sections are not loaded; use %s (a struct value)", t, f.Name, f.Type, f.Type.Elem())
				}
				return fmt.Errorf("xenon: config field %s.%s: %s holds env tags, but sections in slices, arrays and maps are not loaded; "+
					"use one struct field per section, or a comma-separated env value", t, f.Name, f.Type)
			}
			continue
		}
		if name == "" || name == "-" {
			if name == "-" {
				continue
			}
			return fmt.Errorf("xenon: config field %s.%s: empty env name", t, f.Name)
		}
		cf := configField{name: prefix + name, def: f.Tag.Get("default"), offset: base + f.Offset, kind: f.Type.String(), isZero: zeroCheck(f.Type)}
		var err error
		switch {
		case f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() != reflect.Uint8:
			var ms func(unsafe.Pointer, []string) error
			if ms, err = sliceSetter(f.Type); err == nil {
				cf.kind = "comma-separated list of " + f.Type.Elem().String()
				cf.set = func(p unsafe.Pointer, s string) error {
					parts := strings.Split(s, ",")
					for i := range parts {
						parts[i] = strings.TrimSpace(parts[i])
					}
					return ms(p, parts)
				}
			}
		default:
			if f.Type.Kind() == reflect.Pointer {
				cf.kind = f.Type.Elem().String()
			}
			cf.set, err = setterFor(f.Type)
		}
		if err != nil {
			return fmt.Errorf("xenon: config field %s.%s: %w", t, f.Name, err)
		}
		var def unsafe.Pointer
		if cf.def != "" { // a bad default is a bug in the program, not in the environment
			def = reflect.New(f.Type).UnsafePointer()
			if err := cf.set(def, cf.def); err != nil {
				return fmt.Errorf("xenon: config field %s.%s: default %q for %s is not a valid %s", t, f.Name, cf.def, cf.name, cf.kind)
			}
		}
		var broken string // first rule the default fails
		if tag := f.Tag.Get("validate"); tag != "" && tag != "-" {
			for _, part := range strings.Split(tag, ",") {
				switch part = strings.TrimSpace(part); part {
				case "":
				case "omitempty":
					cf.omitempty = true
				default:
					r, err := buildRule(cf.name, f.Type, part)
					if err != nil {
						return fmt.Errorf("xenon: config field %s.%s: %w", t, f.Name, err)
					}
					if def != nil && !r.check(def) && broken == "" {
						broken = part
					}
					cf.rules = append(cf.rules, r)
				}
			}
		}
		if broken != "" && !(cf.omitempty && cf.isZero(def)) {
			return fmt.Errorf("xenon: config field %s.%s: %w", t, f.Name, defaultBreaksRule(cf.def, broken))
		}
		if msg, ok := f.Tag.Lookup("message"); ok {
			if len(cf.rules) == 0 {
				return fmt.Errorf("xenon: config field %s.%s has a message tag but no validate rules for it to replace", t, f.Name)
			}
			for i := range cf.rules {
				cf.rules[i].msg, cf.rules[i].custom = msg, true
			}
		}
		*out = append(*out, cf)
	}
	return nil
}

// configSection returns the struct type behind a pointer, slice, array or
// map field (any depth), or nil.
func configSection(t reflect.Type) reflect.Type {
	for {
		switch t.Kind() {
		case reflect.Pointer, reflect.Slice, reflect.Array, reflect.Map:
			t = t.Elem()
		case reflect.Struct:
			if isOpaqueStruct(t) {
				return nil
			}
			return t
		default:
			return nil
		}
	}
}

func hasEnvTags(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if _, ok := f.Tag.Lookup("env"); ok {
			return true
		}
		if inner := configSection(f.Type); inner != nil && hasEnvTags(inner, seen) {
			return true
		}
	}
	return false
}

// source combines the lookup with any env files (lookup wins).
func (l *configLoader) source() (func(string) (string, bool), error) {
	if len(l.files) == 0 {
		return l.lookup, nil
	}
	fileVals := map[string]string{}
	for _, path := range l.files {
		vals, err := readEnvFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for k, v := range vals {
			if _, ok := fileVals[k]; !ok {
				fileVals[k] = v
			}
		}
	}
	lookup := l.lookup
	return func(name string) (string, bool) {
		if v, ok := lookup(name); ok {
			return v, true
		}
		v, ok := fileVals[name]
		return v, ok
	}, nil
}

// readEnvFile parses KEY=VALUE lines. Blank lines and # comments are skipped,
// an optional "export " prefix is allowed, and values may be wrapped in
// single or double quotes. A # preceded by whitespace starts a comment in an
// unquoted value; inside quotes it is kept.
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	vals := map[string]string{}
	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			return nil, fmt.Errorf("xenon: %s:%d: expected KEY=VALUE", path, n)
		}
		v, err := envValue(v)
		if err != nil {
			return nil, fmt.Errorf("xenon: %s:%d: %s: %w", path, n, k, err)
		}
		vals[k] = v
	}
	return vals, sc.Err()
}

// envValue strips surrounding whitespace, quotes and trailing comments from
// the text after "KEY=". A # starts a comment when whitespace comes before
// it, including the whitespace right after the "=" ("KEY= # note" is empty).
func envValue(raw string) (string, error) {
	if lead := strings.TrimLeft(raw, " \t"); len(lead) < len(raw) && strings.HasPrefix(lead, "#") {
		return "", nil
	}
	v := strings.TrimSpace(raw)
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		end := strings.IndexByte(v[1:], v[0])
		if end < 0 {
			return "", errors.New("missing closing quote")
		}
		rest := strings.TrimSpace(v[end+2:])
		if rest != "" && rest[0] != '#' {
			return "", fmt.Errorf("unexpected %q after the closing quote", rest)
		}
		return v[1 : end+1], nil
	}
	for i := 1; i < len(v); i++ {
		if v[i] == '#' && (v[i-1] == ' ' || v[i-1] == '\t') {
			return strings.TrimSpace(v[:i]), nil
		}
	}
	return v, nil
}
