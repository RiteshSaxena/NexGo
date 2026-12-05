package nexgo

import (
	"encoding"
	"fmt"
	"net/http"
	"reflect"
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
	def      string
	offset   uintptr
	typ      reflect.Type
	set      func(p unsafe.Pointer, s string) error
	multi    bool                                        // []string from repeated query keys
	multiSet func(p unsafe.Pointer, vals []string) error // other slices from repeated query keys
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
		return nil, fmt.Errorf("nexgo: handler input must be a struct, got %s", t)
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
		if !f.IsExported() {
			continue
		}
		src, name, ok := sourceTag(f)
		if !ok {
			if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
				if err := b.walk(f.Type, base+f.Offset); err != nil {
					return err
				}
				continue
			}
			if f.Tag.Get("json") != "-" {
				b.hasBody = true
			}
			continue
		}
		fb := fieldBinder{src: src, name: name, def: f.Tag.Get("default"), offset: base + f.Offset, typ: f.Type, kind: f.Type.String()}
		if f.Type.Kind() == reflect.Pointer {
			fb.kind = f.Type.Elem().String() // "must be a valid int", not "*int"
		}
		if src == srcQuery && f.Type.Kind() == reflect.Slice {
			et := f.Type.Elem()
			if et.Kind() == reflect.String && !reflect.PointerTo(et).Implements(textUnmarshaler) {
				fb.multi = true
			} else {
				ms, err := sliceSetter(f.Type)
				if err != nil {
					return fmt.Errorf("nexgo: field %s.%s: %w", t, f.Name, err)
				}
				fb.multiSet, fb.kind = ms, et.String()
			}
		} else {
			set, err := setterFor(f.Type)
			if err != nil {
				return fmt.Errorf("nexgo: field %s.%s: %w", t, f.Name, err)
			}
			fb.set = set
		}
		b.fields = append(b.fields, fb)
	}
	return nil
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
					continue
				}
				if f.multi {
					*(*[]string)(fp) = vals
				} else if err := f.multiSet(fp, vals); err != nil {
					return BadRequest(fmt.Sprintf("each value in %s must be a valid %s", f.name, f.kind)).WithCause(err)
				}
				continue
			}
			s = c.Query(f.name)
		case srcHeader:
			s = c.Request.Header.Get(f.name)
		}
		if s == "" {
			s = f.def
			if s == "" {
				continue
			}
		}
		if err := f.set(fp, s); err != nil {
			return BadRequest(fmt.Sprintf("%s must be a valid %s", f.name, f.kind)).WithCause(err)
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
	return ct == "application/json" || strings.HasSuffix(ct, "+json")
}
