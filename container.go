package nexgo

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// The container does all of its reflection at startup. Once Create returns,
// every provider is a plain Go value and nothing here runs per request.

type providerInst struct {
	token  reflect.Type
	fn     reflect.Value
	value  reflect.Value
	module *moduleInst
	state  uint8 // 0 = pending, 1 = resolving, 2 = ready
}

type moduleInst struct {
	def         *ModuleDef
	name        string
	providers   map[reflect.Type]*providerInst
	order       []*providerInst
	imports     []*moduleInst
	exports     map[reflect.Type]*providerInst
	exportState uint8
	controllers []Controller
}

type container struct {
	modules   map[*ModuleDef]*moduleInst
	ordered   []*moduleInst // imports before importers
	globals   []*moduleInst
	builtins  map[reflect.Type]reflect.Value
	overrides map[reflect.Type]reflect.Value
	instances []any // every provider + controller, in creation order
	seen      map[any]bool
	stack     []string
	anon      int
}

var errType = reflect.TypeFor[error]()

func newContainer() *container {
	return &container{
		modules:   map[*ModuleDef]*moduleInst{},
		builtins:  map[reflect.Type]reflect.Value{},
		overrides: map[reflect.Type]reflect.Value{},
		seen:      map[any]bool{},
	}
}

func (c *container) build(root *ModuleDef) (*moduleInst, error) {
	if root == nil {
		return nil, errors.New("nexgo: root module is nil")
	}
	rootInst, err := c.register(root, nil)
	if err != nil {
		return nil, err
	}
	if err := c.checkOverrides(); err != nil {
		return nil, err
	}
	for _, m := range c.ordered {
		if err := c.computeExports(m); err != nil {
			return nil, err
		}
	}
	for _, m := range c.ordered {
		for _, p := range m.order {
			if err := c.resolve(p); err != nil {
				return nil, err
			}
		}
		for _, ctor := range m.def.opts.Controllers {
			if ctrl, ok := ctor.(Controller); ok { // built by the caller, not a constructor
				m.controllers = append(m.controllers, ctrl)
				c.track(ctrl)
				continue
			}
			v, err := c.invoke(m, ctor, "controller")
			if err != nil {
				return nil, err
			}
			ctrl, ok := v.Interface().(Controller)
			if !ok {
				return nil, fmt.Errorf("nexgo: %s in %s does not implement nexgo.Controller (missing Routes(*nexgo.Router) method)", v.Type(), m.name)
			}
			m.controllers = append(m.controllers, ctrl)
			c.track(ctrl)
		}
	}
	return rootInst, nil
}

func (c *container) register(def *ModuleDef, path []string) (*moduleInst, error) {
	if m, ok := c.modules[def]; ok {
		return m, nil
	}
	name := def.opts.Name
	if name == "" {
		c.anon++
		name = fmt.Sprintf("Module#%d", c.anon)
	}
	m := &moduleInst{
		def:       def,
		name:      name,
		providers: map[reflect.Type]*providerInst{},
		exports:   map[reflect.Type]*providerInst{},
	}
	c.modules[def] = m // registered before recursing, so import cycles terminate
	path = append(path, name)
	for i, imp := range def.opts.Imports {
		if imp == nil {
			return nil, fmt.Errorf("nexgo: %s imports a nil module at index [%d] (import path: %s). "+
				"This usually means a package-level module variable is used before it is initialized",
				name, i, strings.Join(path, " -> "))
		}
		im, err := c.register(imp, path)
		if err != nil {
			return nil, err
		}
		m.imports = append(m.imports, im)
	}
	for i, raw := range def.opts.Providers {
		p, err := toProvider(raw)
		if err != nil {
			return nil, fmt.Errorf("nexgo: %s provider at index [%d]: %w", name, i, err)
		}
		if _, dup := m.providers[p.token]; dup {
			return nil, fmt.Errorf("nexgo: %s registers %s more than once", name, p.token)
		}
		pi := &providerInst{token: p.token, fn: p.fn, value: p.value, module: m}
		m.providers[p.token] = pi
		m.order = append(m.order, pi)
	}
	if def.opts.Global {
		c.globals = append(c.globals, m)
	}
	c.ordered = append(c.ordered, m)
	return m, nil
}

func toProvider(raw any) (Provider, error) {
	switch p := raw.(type) {
	case Provider:
		if p.value.IsValid() {
			return p, nil
		}
		if err := checkCtor(p.fn); err != nil {
			return p, err
		}
		if out := p.fn.Type().Out(0); !out.AssignableTo(p.token) {
			return p, fmt.Errorf("constructor returns %s, which is not assignable to token %s", out, p.token)
		}
		return p, nil
	case nil:
		return Provider{}, errors.New("provider is nil")
	}
	fn := reflect.ValueOf(raw)
	if err := checkCtor(fn); err != nil {
		return Provider{}, fmt.Errorf("%w (use nexgo.Value(x) to register a plain value)", err)
	}
	return Provider{token: fn.Type().Out(0), fn: fn}, nil
}

func checkCtor(fn reflect.Value) error {
	if !fn.IsValid() || fn.Kind() != reflect.Func {
		return fmt.Errorf("expected a constructor func, got %v", typeName(fn))
	}
	t := fn.Type()
	if t.IsVariadic() {
		return fmt.Errorf("constructor %s must not be variadic", t)
	}
	switch {
	case t.NumOut() == 1 && t.Out(0) != errType:
	case t.NumOut() == 2 && t.Out(1) == errType:
	default:
		return fmt.Errorf("constructor %s must return T or (T, error)", t)
	}
	return nil
}

func typeName(v reflect.Value) string {
	if !v.IsValid() {
		return "nil"
	}
	return v.Type().String()
}

func (c *container) computeExports(m *moduleInst) error {
	switch m.exportState {
	case 2:
		return nil
	case 1:
		return nil // re-export cycle; whatever is computed so far is visible
	}
	m.exportState = 1
	for i, raw := range m.def.opts.Exports {
		if def, ok := raw.(*ModuleDef); ok {
			im := c.modules[def]
			if im == nil || !m.importsModule(im) {
				return fmt.Errorf("nexgo: %s re-exports %s, which it does not import", m.name, moduleName(def))
			}
			if err := c.computeExports(im); err != nil {
				return err
			}
			for t, p := range im.exports {
				m.exports[t] = p
			}
			continue
		}
		tok, err := exportToken(raw)
		if err != nil {
			return fmt.Errorf("nexgo: %s export at index [%d]: %w", m.name, i, err)
		}
		if p, ok := m.providers[tok]; ok {
			m.exports[tok] = p
			continue
		}
		found := false
		for _, im := range m.imports {
			if err := c.computeExports(im); err != nil {
				return err
			}
			if p, ok := im.exports[tok]; ok {
				m.exports[tok] = p
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("nexgo: %s cannot export %s: it is neither a provider of this module nor exported by one of its imports", m.name, tok)
		}
	}
	m.exportState = 2
	return nil
}

func moduleName(def *ModuleDef) string {
	if def.opts.Name != "" {
		return def.opts.Name
	}
	return "an unnamed module"
}

func (m *moduleInst) importsModule(im *moduleInst) bool {
	for _, x := range m.imports {
		if x == im {
			return true
		}
	}
	return false
}

func exportToken(raw any) (reflect.Type, error) {
	switch e := raw.(type) {
	case reflect.Type:
		return e, nil
	case Provider:
		return e.token, nil
	}
	v := reflect.ValueOf(raw)
	if err := checkCtor(v); err != nil {
		return nil, errors.New("exports must be a constructor, nexgo.Token[T](), a Provider or a *ModuleDef")
	}
	return v.Type().Out(0), nil
}

// lookup finds a provider visible from module m: its own providers, then its
// imports' exports, then global modules. Two imports (or two global modules)
// exporting different providers for t is an error rather than a silent pick
// by order; the same provider reached through two paths is fine.
func (c *container) lookup(m *moduleInst, t reflect.Type) (*providerInst, error) {
	if p, ok := m.providers[t]; ok {
		return p, nil
	}
	if p, err := pickExport(m, t, m.imports, "imports"); p != nil || err != nil {
		return p, err
	}
	globals := make([]*moduleInst, 0, len(c.globals))
	for _, g := range c.globals {
		if g != m {
			globals = append(globals, g)
		}
	}
	return pickExport(m, t, globals, "sees as global modules")
}

func pickExport(m *moduleInst, t reflect.Type, from []*moduleInst, how string) (*providerInst, error) {
	var found *providerInst
	var foundIn *moduleInst
	for _, im := range from {
		p, ok := im.exports[t]
		if !ok {
			continue
		}
		if found == nil {
			found, foundIn = p, im
		} else if p != found {
			fix := "import only one of them, or register one under a different token"
			if foundIn.name == im.name {
				// Usually a module function such as nexgo.ConfigModule called
				// in two places: each call is a separate module (and load).
				fix = "they are two copies of the same module, made by calling its function (such as nexgo.ConfigModule) more than once; " +
					"call it once, store the result in a variable, and import that variable everywhere"
			}
			return nil, fmt.Errorf("nexgo: %s is exported by both %s and %s, which %s %s, so it is ambiguous which one to inject; %s",
				t, foundIn.name, im.name, m.name, how, fix)
		}
	}
	return found, nil
}

// checkOverrides rejects overrides that match no registered provider: a typo
// or a wrong type (T vs *T) would otherwise silently use the real dependency.
func (c *container) checkOverrides() error {
	var missing []string
	for tok := range c.overrides {
		found := false
		for _, m := range c.modules {
			if _, ok := m.providers[tok]; ok {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, tok.String())
		}
	}
	if len(missing) == 0 {
		return nil
	}
	slices.Sort(missing)
	return fmt.Errorf("nexgo: Override[%s]: no provider of that type is registered in any module", strings.Join(missing, "], Override["))
}

func (c *container) resolve(p *providerInst) error {
	switch p.state {
	case 2:
		return nil
	case 1:
		return fmt.Errorf("nexgo: circular dependency detected: %s -> %s", strings.Join(c.stack, " -> "), p.token)
	}
	if ov, ok := c.overrides[p.token]; ok {
		p.value, p.state = ov, 2
		c.track(ov.Interface())
		return nil
	}
	if p.value.IsValid() {
		p.state = 2
		c.track(p.value.Interface())
		return nil
	}
	p.state = 1
	c.stack = append(c.stack, p.token.String())
	v, err := c.call(p.module, p.fn, p.token.String())
	c.stack = c.stack[:len(c.stack)-1]
	if err != nil {
		return err
	}
	out := reflect.New(p.token).Elem()
	out.Set(v)
	p.value, p.state = out, 2
	c.track(out.Interface())
	return nil
}

// invoke calls a constructor with dependencies resolved in module m's scope.
// Used for controllers and DI-aware guards/interceptors/filters.
func (c *container) invoke(m *moduleInst, ctor any, kind string) (reflect.Value, error) {
	fn := reflect.ValueOf(ctor)
	if err := checkCtor(fn); err != nil {
		return reflect.Value{}, fmt.Errorf("nexgo: %s in %s: %w", kind, m.name, err)
	}
	return c.call(m, fn, fn.Type().Out(0).String())
}

func (c *container) call(m *moduleInst, fn reflect.Value, what string) (reflect.Value, error) {
	ft := fn.Type()
	args := make([]reflect.Value, ft.NumIn())
	for i := range args {
		at := ft.In(i)
		dep, err := c.lookup(m, at)
		if err != nil {
			return reflect.Value{}, err
		}
		if dep != nil {
			if err := c.resolve(dep); err != nil {
				return reflect.Value{}, err
			}
			args[i] = dep.value
			continue
		}
		if b, ok := c.builtins[at]; ok {
			args[i] = b
			continue
		}
		return reflect.Value{}, c.missingDep(m, what, ft, i)
	}
	out := fn.Call(args)
	if len(out) == 2 && !out[1].IsNil() {
		return reflect.Value{}, fmt.Errorf("nexgo: constructing %s failed: %w", what, out[1].Interface().(error))
	}
	return out[0], nil
}

func (c *container) missingDep(m *moduleInst, what string, ft reflect.Type, idx int) error {
	sig := make([]string, ft.NumIn())
	for i := range sig {
		if i == idx {
			sig[i] = "?"
		} else {
			sig[i] = ft.In(i).String()
		}
	}
	return fmt.Errorf("NexGo can't resolve dependencies of %s (%s). Please make sure that the argument %s at index [%d] is available in the %s context.\n"+
		"Potential solutions:\n"+
		"  - If %s is a provider, is it part of %s's Providers?\n"+
		"  - If %s comes from another module, does that module export it, and does %s import that module?",
		what, strings.Join(sig, ", "), ft.In(idx), idx, m.name,
		ft.In(idx), m.name, ft.In(idx), m.name)
}

func (c *container) track(v any) {
	if v == nil {
		return
	}
	// The same pointer can be registered in two modules; run its hooks once.
	if reflect.TypeOf(v).Kind() == reflect.Pointer {
		if c.seen[v] {
			return
		}
		c.seen[v] = true
	}
	c.instances = append(c.instances, v)
}

// find returns the first provider for t in any module.
func (c *container) find(t reflect.Type) (reflect.Value, bool) {
	for _, m := range c.ordered {
		if p, ok := m.providers[t]; ok && p.state == 2 {
			return p.value, true
		}
	}
	if b, ok := c.builtins[t]; ok {
		return b, true
	}
	return reflect.Value{}, false
}
