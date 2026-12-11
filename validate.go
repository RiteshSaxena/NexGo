package xenon

import (
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"
)

// Struct-tag validation, compiled once per DTO type at startup, so
// requests are validated without reflection.
//
// Supported rules (comma separated):
//
//	required        non-zero value / non-empty string, slice or map / non-nil pointer
//	omitempty       skip the remaining rules when the value is zero
//	min=N, max=N    string length (runes), number value, or slice/map length
//	len=N           exact string length, or slice/map length
//	email, url, uuid
//	oneof=a b c     value must be one of the listed strings/numbers
//
// Nested structs, *struct and []struct fields are validated recursively.
// All failures are collected and returned together as a 400 whose "message"
// is a list of human-readable strings.

type check func(p unsafe.Pointer) bool

type rule struct {
	check check
	msg   string
}

// fieldRule is a rule as written on a field, keeping its name and argument
// for FieldError.
type fieldRule struct {
	rule
	key, param string
	custom     bool // msg comes from the field's `message` tag, used as is
}

type fieldRules struct {
	name        string
	in          string // "path", "query", "header" or "body", for FieldError.In
	offset      uintptr
	omitempty   bool
	isZero      check
	rules       []fieldRule
	nested      *structValidator
	nestedOff   uintptr // offset of the nested value within the field (Optional's Value)
	gate        check   // when set, nested values are only checked if it passes
	nestedPtr   bool
	nestedSl    bool    // validating []struct or []*struct
	nestedSlPtr bool    // elements are pointers
	elemSize    uintptr // size of one slice element
}

type structValidator struct {
	fields []fieldRules
}

func compileValidator(t reflect.Type) (*structValidator, error) {
	return compileStruct(t, map[reflect.Type]*structValidator{})
}

func compileStruct(t reflect.Type, seen map[reflect.Type]*structValidator) (*structValidator, error) {
	if v, ok := seen[t]; ok {
		return v, nil
	}
	sv := &structValidator{}
	seen[t] = sv
	if err := sv.walk(t, 0, seen); err != nil {
		return nil, err
	}
	if len(sv.fields) == 0 {
		seen[t] = nil
		return nil, nil
	}
	return sv, nil
}

func (sv *structValidator) walk(t reflect.Type, base uintptr, seen map[reflect.Type]*structValidator) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("validate") == "" {
			if err := sv.walk(f.Type, base+f.Offset, seen); err != nil { // even if its type is unexported
				return err
			}
			continue
		}
		if !f.IsExported() {
			if tag := f.Tag.Get("validate"); tag != "" && tag != "-" {
				return unexportedTag(t, f, "validate")
			}
			continue
		}
		fr := fieldRules{name: fieldName(f), in: sourceName(f), offset: base + f.Offset, isZero: zeroCheck(f.Type)}
		var def unsafe.Pointer // the field's default, checked against its rules below
		if _, _, bound := sourceTag(f); bound {
			def = defaultValue(f.Type, f.Tag.Get("default"))
		}
		var broken string // first rule the default fails
		if tag := f.Tag.Get("validate"); tag != "" && tag != "-" {
			for _, part := range strings.Split(tag, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				if part == "omitempty" {
					fr.omitempty = true
					continue
				}
				r, err := buildRule(fr.name, f.Type, part)
				if err != nil {
					return fmt.Errorf("xenon: %s.%s: %w", t, f.Name, err)
				}
				if def != nil && !r.check(def) && broken == "" {
					broken = part
				}
				fr.rules = append(fr.rules, r)
			}
		}
		if broken != "" && !(fr.omitempty && fr.isZero(def)) {
			return fmt.Errorf("xenon: %s.%s: %w", t, f.Name, defaultBreaksRule(f.Tag.Get("default"), broken))
		}
		if msg, ok := f.Tag.Lookup("message"); ok {
			if len(fr.rules) == 0 {
				return fmt.Errorf("xenon: %s.%s has a message tag but no validate rules for it to replace", t, f.Name)
			}
			for i := range fr.rules {
				fr.rules[i].msg, fr.rules[i].custom = msg, true
			}
		}
		// Recurse into nested DTOs, including the Value of an Optional.
		ft := f.Type
		if l := optionalLayout(ft); l != nil {
			ft, fr.nestedOff, fr.gate = l.elem, l.value, l.hasValue
		}
		if err := fr.setNested(ft, seen); err != nil {
			return err
		}
		if len(fr.rules) > 0 || fr.nested != nil {
			sv.fields = append(sv.fields, fr)
		}
	}
	return nil
}

// setNested compiles the validator for a struct, *struct, []struct or
// []*struct field type, if it is one.
func (fr *fieldRules) setNested(ft reflect.Type, seen map[reflect.Type]*structValidator) error {
	var target reflect.Type
	switch {
	case ft.Kind() == reflect.Struct:
		target = ft
	case ft.Kind() == reflect.Pointer && ft.Elem().Kind() == reflect.Struct:
		target, fr.nestedPtr = ft.Elem(), true
	case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Struct:
		target, fr.nestedSl, fr.elemSize = ft.Elem(), true, ft.Elem().Size()
	case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.Pointer && ft.Elem().Elem().Kind() == reflect.Struct:
		target, fr.nestedSl, fr.nestedSlPtr, fr.elemSize = ft.Elem().Elem(), true, true, ft.Elem().Size()
	default:
		return nil
	}
	if isOpaqueStruct(target) || optionalLayout(target) != nil {
		fr.nestedPtr, fr.nestedSl, fr.nestedSlPtr = false, false, false
		return nil
	}
	n, err := compileStruct(target, seen)
	fr.nested = n
	return err
}

// defaultValue converts a default tag at startup so it can be checked against
// the field's own rules. It returns nil if there is no default, or if it
// doesn't convert (the binder and config loader report that).
func defaultValue(t reflect.Type, def string) unsafe.Pointer {
	if def == "" {
		return nil
	}
	p := reflect.New(t).UnsafePointer()
	if t.Kind() == reflect.Slice && t.Elem().Kind() != reflect.Uint8 {
		if ms, err := sliceSetter(t); err != nil || ms(p, splitList(def)) != nil {
			return nil
		}
		return p
	}
	if set, err := setterFor(t); err != nil || set(p, def) != nil {
		return nil
	}
	return p
}

// defaultBreaksRule reports a default that its own validate rule rejects,
// which would otherwise fail every request (or config load) that relies on it.
func defaultBreaksRule(def, rule string) error {
	return fmt.Errorf("default %q breaks its own rule %q; change the default or the rule", def, rule)
}

// isOpaqueStruct reports structs (like time.Time) that should not be walked.
func isOpaqueStruct(t reflect.Type) bool {
	return t.PkgPath() == "time" || reflect.PointerTo(t).Implements(textUnmarshaler)
}

func fieldName(f reflect.StructField) string {
	for _, key := range []string{"json", "param", "query", "header"} {
		if v, ok := f.Tag.Lookup(key); ok {
			if name, _, _ := strings.Cut(v, ","); name != "" && name != "-" {
				return name
			}
		}
	}
	return f.Name
}

// validate checks the struct at p and appends a FieldError for every failed
// rule to errs. Valid input is checked without building any strings, so it
// allocates nothing; field paths ("items.3.qty") are built in a second pass
// only when something failed.
func (sv *structValidator) validate(p unsafe.Pointer, errs []FieldError) []FieldError {
	if _, ok := sv.walkRules(p, "", nil, false); ok {
		return errs
	}
	errs, _ = sv.walkRules(p, "", errs, true)
	return errs
}

// walkRules runs every rule. With collect false it stops at the first failure
// and builds nothing; with collect true it appends a FieldError per failure.
func (sv *structValidator) walkRules(p unsafe.Pointer, prefix string, errs []FieldError, collect bool) ([]FieldError, bool) {
	ok := true
	for i := range sv.fields {
		f := &sv.fields[i]
		fp := unsafe.Add(p, f.offset)
		if !(f.omitempty && f.isZero(fp)) {
			for _, r := range f.rules {
				if !r.check(fp) {
					if !collect {
						return errs, false
					}
					msg := r.msg
					if !r.custom {
						msg = prefix + msg
					}
					in := f.in
					if prefix != "" {
						in = "body" // nested fields only come from the body
					}
					errs, ok = append(errs, FieldError{Field: prefix + f.name, In: in, Rule: r.key, Param: r.param, Message: msg}), false
				}
			}
		}
		if f.nested == nil || (f.gate != nil && !f.gate(fp)) {
			continue
		}
		fp = unsafe.Add(fp, f.nestedOff)
		var sub string
		if collect {
			sub = prefix + f.name + "."
		}
		nestedOK := true
		switch {
		case f.nestedPtr:
			if ptr := *(*unsafe.Pointer)(fp); ptr != nil {
				errs, nestedOK = f.nested.walkRules(ptr, sub, errs, collect)
			}
		case f.nestedSl:
			data, n := *(*unsafe.Pointer)(fp), len(*(*[]byte)(fp)) // any slice header
			for j := 0; j < n && (nestedOK || collect); j++ {
				ep := unsafe.Add(data, uintptr(j)*f.elemSize)
				if f.nestedSlPtr {
					if ep = *(*unsafe.Pointer)(ep); ep == nil {
						continue
					}
				}
				var elem string
				if collect {
					elem = sub + strconv.Itoa(j) + "."
				}
				var elemOK bool
				errs, elemOK = f.nested.walkRules(ep, elem, errs, collect)
				nestedOK = nestedOK && elemOK
			}
		default:
			errs, nestedOK = f.nested.walkRules(fp, sub, errs, collect)
		}
		if !nestedOK {
			if !collect {
				return errs, false
			}
			ok = false
		}
	}
	return errs, ok
}

func zeroCheck(t reflect.Type) check {
	if l := optionalLayout(t); l != nil {
		return func(p unsafe.Pointer) bool { return !l.hasValue(p) } // absent or null
	}
	switch t.Kind() {
	case reflect.String:
		return func(p unsafe.Pointer) bool { return *(*string)(p) == "" }
	case reflect.Pointer, reflect.Map, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		return func(p unsafe.Pointer) bool { return *(*unsafe.Pointer)(p) == nil }
	case reflect.Slice:
		return func(p unsafe.Pointer) bool { return len(*(*[]byte)(p)) == 0 }
	}
	if num := numReader(t); num != nil {
		return func(p unsafe.Pointer) bool { return num(p) == 0 }
	}
	return func(p unsafe.Pointer) bool { return reflect.NewAt(t, p).Elem().IsZero() }
}

func numReader(t reflect.Type) func(unsafe.Pointer) float64 {
	switch t.Kind() {
	case reflect.Int:
		return func(p unsafe.Pointer) float64 { return float64(*(*int)(p)) }
	case reflect.Int8:
		return func(p unsafe.Pointer) float64 { return float64(*(*int8)(p)) }
	case reflect.Int16:
		return func(p unsafe.Pointer) float64 { return float64(*(*int16)(p)) }
	case reflect.Int32:
		return func(p unsafe.Pointer) float64 { return float64(*(*int32)(p)) }
	case reflect.Int64:
		return func(p unsafe.Pointer) float64 { return float64(*(*int64)(p)) }
	case reflect.Uint:
		return func(p unsafe.Pointer) float64 { return float64(*(*uint)(p)) }
	case reflect.Uint8:
		return func(p unsafe.Pointer) float64 { return float64(*(*uint8)(p)) }
	case reflect.Uint16:
		return func(p unsafe.Pointer) float64 { return float64(*(*uint16)(p)) }
	case reflect.Uint32:
		return func(p unsafe.Pointer) float64 { return float64(*(*uint32)(p)) }
	case reflect.Uint64:
		return func(p unsafe.Pointer) float64 { return float64(*(*uint64)(p)) }
	case reflect.Float32:
		return func(p unsafe.Pointer) float64 { return float64(*(*float32)(p)) }
	case reflect.Float64:
		return func(p unsafe.Pointer) float64 { return *(*float64)(p) }
	}
	return nil
}

// lenReader returns a length accessor for strings (runes), slices and maps.
func lenReader(t reflect.Type) func(unsafe.Pointer) int {
	switch t.Kind() {
	case reflect.String:
		return func(p unsafe.Pointer) int { return utf8.RuneCountInString(*(*string)(p)) }
	case reflect.Slice:
		return func(p unsafe.Pointer) int { return len(*(*[]byte)(p)) }
	case reflect.Map:
		return func(p unsafe.Pointer) int { return reflect.NewAt(t, p).Elem().Len() }
	}
	return nil
}

func buildRule(name string, t reflect.Type, spec string) (fieldRule, error) {
	key, arg, _ := strings.Cut(spec, "=")
	r, err := buildCheck(name, t, spec)
	return fieldRule{rule: r, key: key, param: arg}, err
}

func buildCheck(name string, t reflect.Type, spec string) (rule, error) {
	key, arg, _ := strings.Cut(spec, "=")
	if l := optionalLayout(t); l != nil {
		// Present with a value: the rule applies to Value. Absent or null
		// passes, except for required.
		if key == "required" {
			return rule{l.hasValue, name + " should not be empty"}, nil
		}
		inner, err := buildCheck(name, l.elem, spec)
		if err != nil {
			return rule{}, err
		}
		check, off := inner.check, l.value
		inner.check = func(p unsafe.Pointer) bool { return !l.hasValue(p) || check(unsafe.Add(p, off)) }
		return inner, nil
	}
	if t.Kind() == reflect.Pointer && key != "required" {
		// Optional value: the rule applies to what the pointer points to, and
		// nil passes (use required to reject nil).
		inner, err := buildCheck(name, t.Elem(), spec)
		if err != nil {
			return rule{}, err
		}
		check := inner.check
		inner.check = func(p unsafe.Pointer) bool {
			ptr := *(*unsafe.Pointer)(p)
			return ptr == nil || check(ptr)
		}
		return inner, nil
	}
	isStr := t.Kind() == reflect.String
	switch key {
	case "required":
		z := zeroCheck(t)
		return rule{func(p unsafe.Pointer) bool { return !z(p) }, name + " should not be empty"}, nil

	case "min", "max", "len":
		n, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			return rule{}, fmt.Errorf("rule %q needs a numeric argument", spec)
		}
		if l := lenReader(t); l != nil {
			want := int(n)
			unit := " characters"
			if !isStr {
				unit = " elements"
			}
			switch key {
			case "min":
				msg := fmt.Sprintf("%s must be longer than or equal to %d%s", name, want, unit)
				if !isStr {
					msg = fmt.Sprintf("%s must contain at least %d%s", name, want, unit)
				}
				return rule{func(p unsafe.Pointer) bool { return l(p) >= want }, msg}, nil
			case "max":
				msg := fmt.Sprintf("%s must be shorter than or equal to %d%s", name, want, unit)
				if !isStr {
					msg = fmt.Sprintf("%s must contain no more than %d%s", name, want, unit)
				}
				return rule{func(p unsafe.Pointer) bool { return l(p) <= want }, msg}, nil
			default:
				return rule{func(p unsafe.Pointer) bool { return l(p) == want },
					fmt.Sprintf("%s must be exactly %d%s long", name, want, unit)}, nil
			}
		}
		if num := numReader(t); num != nil {
			switch key {
			case "min":
				return rule{func(p unsafe.Pointer) bool { return num(p) >= n },
					fmt.Sprintf("%s must not be less than %s", name, arg)}, nil
			case "max":
				return rule{func(p unsafe.Pointer) bool { return num(p) <= n },
					fmt.Sprintf("%s must not be greater than %s", name, arg)}, nil
			default:
				return rule{func(p unsafe.Pointer) bool { return num(p) == n },
					fmt.Sprintf("%s must be equal to %s", name, arg)}, nil
			}
		}
		return rule{}, fmt.Errorf("rule %q not supported for %s", key, t)

	case "email", "url", "uuid":
		if !isStr {
			return rule{}, fmt.Errorf("rule %q requires a string field", key)
		}
		fn, msg := isEmail, name+" must be an email"
		switch key {
		case "url":
			fn, msg = isURL, name+" must be a URL address"
		case "uuid":
			fn, msg = isUUID, name+" must be a UUID"
		}
		return rule{func(p unsafe.Pointer) bool { return fn(*(*string)(p)) }, msg}, nil

	case "datetime":
		if !isStr {
			return rule{}, fmt.Errorf("rule %q requires a string field", key)
		}
		if arg == "" {
			return rule{}, fmt.Errorf("rule datetime needs a time layout, such as datetime=2006-01-02")
		}
		return rule{func(p unsafe.Pointer) bool {
			_, err := time.Parse(arg, *(*string)(p))
			return err == nil
		}, fmt.Sprintf("%s must be a date/time in the format %s", name, arg)}, nil

	case "oneof":
		opts := strings.Fields(arg)
		if len(opts) == 0 {
			return rule{}, fmt.Errorf("rule oneof needs values")
		}
		msg := fmt.Sprintf("%s must be one of the following values: %s", name, strings.Join(opts, ", "))
		if isStr {
			return rule{func(p unsafe.Pointer) bool {
				s := *(*string)(p)
				for _, o := range opts {
					if s == o {
						return true
					}
				}
				return false
			}, msg}, nil
		}
		if num := numReader(t); num != nil {
			nums := make([]float64, len(opts))
			for i, o := range opts {
				v, err := strconv.ParseFloat(o, 64)
				if err != nil {
					return rule{}, fmt.Errorf("oneof value %q is not a number", o)
				}
				nums[i] = v
			}
			return rule{func(p unsafe.Pointer) bool {
				v := num(p)
				for _, o := range nums {
					if v == o {
						return true
					}
				}
				return false
			}, msg}, nil
		}
		return rule{}, fmt.Errorf("rule oneof not supported for %s", t)
	}
	return rule{}, fmt.Errorf("unknown validation rule %q", key)
}

func isEmail(s string) bool {
	at := strings.LastIndexByte(s, '@')
	if at <= 0 || at == len(s)-1 || len(s) > 254 {
		return false
	}
	local, domain := s[:at], s[at+1:]
	if len(local) > 64 || strings.ContainsAny(s, " \t\r\n<>()[]\\,;:\"") || strings.Contains(local, "@") {
		return false
	}
	dot := strings.LastIndexByte(domain, '.')
	return dot > 0 && dot < len(domain)-1 && !strings.Contains(domain, "..")
}

func isURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Scheme != "" && u.Host != ""
}

func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
				return false
			}
		}
	}
	return true
}
