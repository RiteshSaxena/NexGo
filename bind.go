package xenon

import (
	"encoding"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

// The binder is compiled once per DTO type at startup into a flat list of
// (offset, setter) pairs. Binding a request then writes straight into the
// struct's memory: no reflection, no map lookups, no allocations for scalars.
//
// DTO tags:
//
//	type ListUsersQuery struct {
//		Page  int    `query:"page" default:"1" validate:"min=1"`
//		Limit int    `query:"limit" default:"20" validate:"max=100"`
//		OrgID string `param:"orgId"`
//		Auth  string `header:"Authorization"`
//		Since *time.Time `query:"since"` // pointer: nil when absent
//		IDs   []int  `query:"id"`        // repeated keys: ?id=1&id=2
//		Name  string `json:"name"` // any field without param/query/header comes from the JSON body
//	}
//
// Fields with a source tag are only ever filled from that source: a JSON body
// cannot set them.

const (
	srcParam = iota
	srcQuery
	srcHeader
)

type fieldBinder struct {
	src      uint8
	name     string
	header   string // canonical form of name, for srcHeader
	def      string
	offset   uintptr
	typ      reflect.Type
	set      func(p unsafe.Pointer, s string) error
	multi    bool                                        // []string from repeated query keys
	multiSet func(p unsafe.Pointer, vals []string) error // other slices from repeated query keys
	defVals  []string                                    // default for slices: the comma-separated list
	kind     string
}

type binder struct {
	fields  []fieldBinder
	hasBody bool
}

var (
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType    = reflect.TypeFor[time.Duration]()
)

func compileBinder(t reflect.Type) (*binder, error) {
	if t.Kind() != reflect.Struct {
		return nil, fmt.Errorf("xenon: handler input must be a struct, got %s", t)
	}
	b := &binder{}
	if err := b.walk(t, 0); err != nil {
		return nil, err
	}
	return b, nil
}

func (b *binder) walk(t reflect.Type, base uintptr) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		src, name, ok := sourceTag(f)
		if !ok && inlinedStruct(f) {
			if err := b.walk(f.Type, base+f.Offset); err != nil {
				return err
			}
			continue
		}
		if !ok && f.Anonymous && f.Type.Kind() == reflect.Pointer {
			if inner := nestedStruct(f.Type); inner != nil && hasSourceTags(inner, map[reflect.Type]bool{}) {
				return fmt.Errorf("xenon: field %s.%s: embedded pointer to a struct with query/param/header tags; embed the struct by value", t, f.Name)
			}
		}
		if !f.IsExported() {
			if ok {
				return unexportedTag(t, f, [...]string{srcParam: "param", srcQuery: "query", srcHeader: "header"}[src])
			}
			continue
		}
		if !ok {
			if f.Tag.Get("json") == "-" {
				continue
			}
			b.hasBody = true
			if inner := nestedStruct(f.Type); inner != nil && hasSourceTags(inner, map[reflect.Type]bool{}) {
				return fmt.Errorf("xenon: field %s.%s: nested struct has query/param/header tags, which only work on fields of the input struct itself or of embedded structs; embed it or move the fields up", t, f.Name)
			}
			continue
		}
		fb := fieldBinder{src: src, name: name, def: f.Tag.Get("default"), offset: base + f.Offset, typ: f.Type, kind: f.Type.String()}
		if f.Type.Kind() == reflect.Pointer {
			fb.kind = f.Type.Elem().String() // "must be a valid int", not "*int"
		}
		if src == srcHeader {
			fb.header = http.CanonicalHeaderKey(name) // so a lowercase tag doesn't allocate per request
		}
		if src == srcQuery && f.Type.Kind() == reflect.Slice {
			et := f.Type.Elem()
			if et.Kind() == reflect.String && !reflect.PointerTo(et).Implements(textUnmarshaler) {
				fb.multi = true
			} else {
				ms, err := sliceSetter(f.Type)
				if err != nil {
					return fmt.Errorf("xenon: field %s.%s: %w", t, f.Name, err)
				}
				fb.multiSet, fb.kind = ms, et.String()
			}
		} else {
			set, err := setterFor(f.Type)
			if err != nil {
				return fmt.Errorf("xenon: field %s.%s: %w", t, f.Name, err)
			}
			fb.set = set
		}
		if err := fb.checkDefault(); err != nil {
			return fmt.Errorf("xenon: field %s.%s: %w", t, f.Name, err)
		}
		b.fields = append(b.fields, fb)
	}
	return nil
}

// checkDefault converts the default once at startup, so a bad default is a
// startup error rather than a 400 blaming the client on every request.
// Slice defaults are comma-separated lists.
func (fb *fieldBinder) checkDefault() error {
	if fb.def == "" {
		return nil
	}
	if fb.multi || fb.multiSet != nil {
		fb.defVals = splitList(fb.def)
		if fb.multiSet != nil {
			if err := fb.multiSet(reflect.New(fb.typ).UnsafePointer(), fb.defVals); err != nil {
				return fmt.Errorf("default %q for %s is not a valid list of %s", fb.def, fb.name, fb.kind)
			}
		}
		return nil
	}
	if err := fb.set(reflect.New(fb.typ).UnsafePointer(), fb.def); err != nil {
		return fmt.Errorf("default %q for %s is not a valid %s", fb.def, fb.name, fb.kind)
	}
	return nil
}

func splitList(s string) []string {
	parts := strings.Split(s, ",")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	return parts
}

// nestedStruct returns the struct type behind a struct, *struct, []struct or
// []*struct field, or nil.
func nestedStruct(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || isOpaqueStruct(t) {
		return nil
	}
	return t
}

func hasSourceTags(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if _, _, ok := sourceTag(f); ok {
			return true
		}
		if inner := nestedStruct(f.Type); inner != nil && hasSourceTags(inner, seen) {
			return true
		}
	}
	return false
}

// paramNames lists the param-tagged fields of an input struct (including
// embedded structs) as field name -> param name.
func paramNames(t reflect.Type) [][2]string {
	var out [][2]string
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		src, name, ok := sourceTag(f)
		if !ok && inlinedStruct(f) {
			out = append(out, paramNames(f.Type)...)
			continue
		}
		if ok && src == srcParam && f.IsExported() {
			out = append(out, [2]string{f.Name, name})
		}
	}
	return out
}

// unexportedTag reports a tag Xenon can't act on: it never writes unexported
// fields, so the tag would be silently ignored.
func unexportedTag(t reflect.Type, f reflect.StructField, tag string) error {
	return fmt.Errorf("xenon: field %s.%s is unexported, so its %s tag has no effect; export the field or remove the tag", t, f.Name, tag)
}

// conversionError reports a param, query or header value that can't be
// converted to its field's type.
func conversionError(c *Ctx, f *fieldBinder, what string, err error) error {
	return &ValidationError{Status: c.app.validationStatus, cause: err, Errors: []FieldError{{
		Field: f.name, In: sourceNames[f.src], Rule: "type", Param: f.kind, Message: what + " must be a valid " + f.kind,
	}}}
}

var sourceNames = [...]string{srcParam: "path", srcQuery: "query", srcHeader: "header"}

// sourceName is where a field's value comes from, for FieldError.In.
func sourceName(f reflect.StructField) string {
	if src, _, ok := sourceTag(f); ok {
		return sourceNames[src]
	}
	return "body"
}

// inlinedStruct reports an embedded struct whose fields are promoted into the
// outer struct: a non-pointer struct without a json name. Its type may be
// unexported; encoding/json inlines it either way, so the binder, validator,
// config loader and OpenAPI generator must too.
func inlinedStruct(f reflect.StructField) bool {
	return f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == ""
}

func sourceTag(f reflect.StructField) (uint8, string, bool) {
	if v, ok := f.Tag.Lookup("param"); ok {
		return srcParam, orName(v, f.Name), true
	}
	if v, ok := f.Tag.Lookup("query"); ok {
		return srcQuery, orName(v, f.Name), true
	}
	if v, ok := f.Tag.Lookup("header"); ok {
		return srcHeader, orName(v, f.Name), true
	}
	return 0, "", false
}

func orName(tag, name string) string {
	if tag == "" {
		return name
	}
	return tag
}

// sliceSetter parses each repeated query value into a new slice of t.
func sliceSetter(t reflect.Type) (func(unsafe.Pointer, []string) error, error) {
	et := t.Elem()
	es, err := setterFor(et)
	if err != nil {
		return nil, err
	}
	size := et.Size()
	return func(p unsafe.Pointer, vals []string) error {
		sl := reflect.MakeSlice(t, len(vals), len(vals))
		base := sl.UnsafePointer()
		for i, v := range vals {
			if err := es(unsafe.Add(base, uintptr(i)*size), v); err != nil {
				return err
			}
		}
		reflect.NewAt(t, p).Elem().Set(sl)
		return nil
	}, nil
}

func setterFor(t reflect.Type) (func(unsafe.Pointer, string) error, error) {
	if t.Kind() == reflect.Pointer {
		// Optional value: allocated only when the request provides it.
		et := t.Elem()
		if et.Kind() == reflect.Pointer {
			return nil, fmt.Errorf("unsupported type %s for param/query/header binding", t)
		}
		es, err := setterFor(et)
		if err != nil {
			return nil, err
		}
		return func(p unsafe.Pointer, s string) error {
			v := reflect.New(et)
			if err := es(v.UnsafePointer(), s); err != nil {
				return err
			}
			*(*unsafe.Pointer)(p) = v.UnsafePointer()
			return nil
		}, nil
	}
	if t == durationType { // "5s", "1h30m"
		return func(p unsafe.Pointer, s string) error {
			d, err := time.ParseDuration(s)
			*(*time.Duration)(p) = d
			return err
		}, nil
	}
	if reflect.PointerTo(t).Implements(textUnmarshaler) {
		return func(p unsafe.Pointer, s string) error {
			return reflect.NewAt(t, p).Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
		}, nil
	}
	switch t.Kind() {
	case reflect.String:
		return func(p unsafe.Pointer, s string) error { *(*string)(p) = s; return nil }, nil
	case reflect.Bool:
		return func(p unsafe.Pointer, s string) error {
			v, err := strconv.ParseBool(s)
			*(*bool)(p) = v
			return err
		}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		bits, k := t.Bits(), t.Kind()
		return func(p unsafe.Pointer, s string) error {
			v, err := strconv.ParseInt(s, 10, bits)
			if err != nil {
				return err
			}
			switch k {
			case reflect.Int:
				*(*int)(p) = int(v)
			case reflect.Int8:
				*(*int8)(p) = int8(v)
			case reflect.Int16:
				*(*int16)(p) = int16(v)
			case reflect.Int32:
				*(*int32)(p) = int32(v)
			default:
				*(*int64)(p) = v
			}
			return nil
		}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		bits, k := t.Bits(), t.Kind()
		return func(p unsafe.Pointer, s string) error {
			v, err := strconv.ParseUint(s, 10, bits)
			if err != nil {
				return err
			}
			switch k {
			case reflect.Uint:
				*(*uint)(p) = uint(v)
			case reflect.Uint8:
				*(*uint8)(p) = uint8(v)
			case reflect.Uint16:
				*(*uint16)(p) = uint16(v)
			case reflect.Uint32:
				*(*uint32)(p) = uint32(v)
			default:
				*(*uint64)(p) = v
			}
			return nil
		}, nil
	case reflect.Float32, reflect.Float64:
		bits := t.Bits()
		return func(p unsafe.Pointer, s string) error {
			v, err := strconv.ParseFloat(s, bits)
			if err != nil {
				return err
			}
			if bits == 32 {
				*(*float32)(p) = float32(v)
			} else {
				*(*float64)(p) = v
			}
			return nil
		}, nil
	}
	return nil, fmt.Errorf("unsupported type %s for param/query/header binding", t)
}

func (b *binder) bind(c *Ctx, dst any, p unsafe.Pointer) error {
	decoded := false
	if b.hasBody && hasBody(c.Request) {
		ct := c.Request.Header.Get("Content-Type")
		if ct != "" && !isJSON(ct) {
			return NewHTTPError(http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		}
		if err := c.Bind(dst); err != nil {
			return err
		}
		decoded = true
	}
	for i := range b.fields {
		f := &b.fields[i]
		fp := unsafe.Add(p, f.offset)
		if decoded {
			// The decoder fills the whole struct; source-tagged fields must
			// only come from their source, so discard anything it put there.
			reflect.NewAt(f.typ, fp).Elem().SetZero()
		}
		var s string
		switch f.src {
		case srcParam:
			s = c.params.get(f.name)
		case srcQuery:
			if f.multi || f.multiSet != nil {
				vals := c.queryAll(f.name)
				if len(vals) == 0 {
					if f.defVals == nil {
						continue
					}
					vals = f.defVals
					if f.multi {
						vals = slices.Clone(vals) // the handler may modify its slice
					}
				}
				if f.multi {
					*(*[]string)(fp) = vals
				} else if err := f.multiSet(fp, vals); err != nil {
					return conversionError(c, f, "each value in "+f.name, err)
				}
				continue
			}
			s = c.Query(f.name)
		case srcHeader:
			if v := c.Request.Header[f.header]; len(v) > 0 {
				s = v[0]
			}
		}
		if s == "" {
			s = f.def
			if s == "" {
				continue
			}
		}
		if err := f.set(fp, s); err != nil {
			return conversionError(c, f, f.name, err)
		}
	}
	return nil
}

func hasBody(r *http.Request) bool {
	return r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0
}

func isJSON(ct string) bool {
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = ct[:i]
	}
	ct = strings.TrimSpace(ct)
	// Media types are case-insensitive (RFC 9110 8.3.1).
	return strings.EqualFold(ct, "application/json") ||
		(len(ct) > 5 && strings.EqualFold(ct[len(ct)-5:], "+json"))
}
