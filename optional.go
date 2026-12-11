package xenon

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"reflect"
	"unsafe"
)

// Optional is a JSON body field that tells three states apart: the key was
// left out, the key was sent as null, or the key was sent with a value. Use
// it for partial updates, where leaving a field out keeps it and sending
// null clears it:
//
//	type UpdateTaskDto struct {
//		Title   xenon.Optional[string] `json:"title"   validate:"min=1"`
//		DueDate xenon.Optional[string] `json:"dueDate" validate:"datetime=2006-01-02"`
//	}
//
//	switch {
//	case !in.DueDate.Present: // left out: keep the current value
//	case in.DueDate.Null:     // null: clear it
//	default:                  // set it to in.DueDate.Value
//	}
//
// Validation rules apply to Value when a value was sent; an absent or null
// field passes them. `required` rejects both absent and null. Fields of
// nested structs in Value are validated too.
//
// Optional works with the built-in JSON codec and any codec that calls
// UnmarshalJSON. It can't be used for param, query or header fields. When
// encoded, an absent or null Optional is null, and `omitzero` leaves out an
// absent one.
type Optional[T any] struct {
	Value   T    // the value sent, when Present and not Null
	Present bool // the key was in the body
	Null    bool // the key was sent as null
}

// Some returns an Optional holding v.
func Some[T any](v T) Optional[T] { return Optional[T]{Value: v, Present: true} }

// Get returns the value and whether one was sent (present and not null).
func (o Optional[T]) Get() (T, bool) { return o.Value, o.Present && !o.Null }

// IsZero reports an absent field, so `omitzero` leaves it out when encoding.
func (o Optional[T]) IsZero() bool { return !o.Present }

// UnmarshalJSONFrom is called by encoding/json/v2 only when the key is
// present.
func (o *Optional[T]) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	o.Present = true
	var zero T
	o.Value = zero
	if dec.PeekKind() == 'n' {
		o.Null = true
		_, err := dec.ReadToken()
		return err
	}
	o.Null = false
	return json.UnmarshalDecode(dec, &o.Value)
}

// UnmarshalJSON supports codecs built on the encoding/json v1 interfaces.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Present = true
	var zero T
	o.Value = zero
	if string(b) == "null" {
		o.Null = true
		return nil
	}
	o.Null = false
	return json.Unmarshal(b, &o.Value)
}

// MarshalJSONTo writes the value, or null when absent or null.
func (o Optional[T]) MarshalJSONTo(enc *jsontext.Encoder) error {
	if !o.Present || o.Null {
		return enc.WriteToken(jsontext.Null)
	}
	return json.MarshalEncode(enc, o.Value)
}

// MarshalJSON supports codecs built on the encoding/json v1 interfaces.
func (o Optional[T]) MarshalJSON() ([]byte, error) {
	if !o.Present || o.Null {
		return []byte("null"), nil
	}
	return json.Marshal(o.Value)
}

func (Optional[T]) optionalValue() reflect.Type { return reflect.TypeFor[T]() }

// optionalField is implemented by every Optional[T]; the binder, validator
// and OpenAPI generator use it to recognise the type at startup.
type optionalField interface{ optionalValue() reflect.Type }

var optionalIface = reflect.TypeFor[optionalField]()

// optLayout locates an Optional's fields inside its memory.
type optLayout struct {
	elem                 reflect.Type
	value, present, null uintptr
}

func optionalLayout(t reflect.Type) *optLayout {
	if t.Kind() != reflect.Struct || !t.Implements(optionalIface) {
		return nil
	}
	v, _ := t.FieldByName("Value")
	p, _ := t.FieldByName("Present")
	n, _ := t.FieldByName("Null")
	return &optLayout{elem: v.Type, value: v.Offset, present: p.Offset, null: n.Offset}
}

// hasValue reports whether the Optional at p was sent with a value.
func (l *optLayout) hasValue(p unsafe.Pointer) bool {
	return *(*bool)(unsafe.Add(p, l.present)) && !*(*bool)(unsafe.Add(p, l.null))
}
