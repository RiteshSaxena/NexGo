package nexgo

import (
	"encoding"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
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
//		Name  string `json:"name"` // any field without param/query/header comes from the JSON body
//	}

const (
	srcParam = iota
	srcQuery
	srcHeader
)

type fieldBinder struct {
	src    uint8
	name   string
	def    string
	offset uintptr
	set    func(p unsafe.Pointer, s string) error
	multi  bool // []string from query
	kind   string
}

type binder struct {
	fields  []fieldBinder
	hasBody bool
}

var textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()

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
		fb := fieldBinder{src: src, name: name, def: f.Tag.Get("default"), offset: base + f.Offset, kind: f.Type.String()}
		if src == srcQuery && f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.String {
			fb.multi = true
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

func setterFor(t reflect.Type) (func(unsafe.Pointer, string) error, error) {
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
	if b.hasBody && hasBody(c.Request) {
		ct := c.Request.Header.Get("Content-Type")
		if ct != "" && !isJSON(ct) {
			return NewHTTPError(http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		}
		if err := c.Bind(dst); err != nil {
			return err
		}
	}
	for i := range b.fields {
		f := &b.fields[i]
		var s string
		switch f.src {
		case srcParam:
			s = c.params.get(f.name)
		case srcQuery:
			if f.multi {
				if vals := c.QueryValues()[f.name]; len(vals) > 0 {
					*(*[]string)(unsafe.Add(p, f.offset)) = vals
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
		if err := f.set(unsafe.Add(p, f.offset), s); err != nil {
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
