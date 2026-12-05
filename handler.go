package nexgo

import (
	"fmt"
	"net/http"
	"reflect"
	"unsafe"
)

// Endpoint is a compiled-at-startup handler. Build one with Handle or Respond.
type Endpoint interface {
	build(b *buildCtx) (CallHandler, error)
}

type buildCtx struct {
	pipes    []Pipe
	validate bool
}

// Handle wraps a typed handler that receives a bound, validated input
// struct (a DTO) built from the path params, query string, headers and JSON body.
//
//	type CreateUserDto struct {
//		Name  string `json:"name"  validate:"required,min=2"`
//		Email string `json:"email" validate:"required,email"`
//	}
//
//	func (c *UsersController) create(ctx *nexgo.Ctx, dto CreateUserDto) (*User, error) {
//		return c.users.Create(ctx.Context(), dto)
//	}
//
//	r.Post("/", nexgo.Handle(c.create))
//
// The result is serialized as JSON (strings as text/plain, []byte as
// octet-stream, Responder values write themselves).
func Handle[Req, Res any](fn func(c *Ctx, in Req) (Res, error)) Endpoint {
	return typedEndpoint[Req, Res]{fn: fn}
}

// Respond wraps a typed handler with no input DTO.
//
//	r.Get("/", nexgo.Respond(c.findAll)) // func(*nexgo.Ctx) ([]User, error)
func Respond[Res any](fn func(c *Ctx) (Res, error)) Endpoint {
	return respondEndpoint[Res]{fn: fn}
}

type typedEndpoint[Req, Res any] struct {
	fn func(*Ctx, Req) (Res, error)
}

func (e typedEndpoint[Req, Res]) build(b *buildCtx) (CallHandler, error) {
	t := reflect.TypeFor[Req]()
	bd, err := compileBinder(t)
	if err != nil {
		return nil, err
	}
	var sv *structValidator
	if b.validate {
		if sv, err = compileValidator(t); err != nil {
			return nil, err
		}
	}
	selfValidates := reflect.PointerTo(t).Implements(reflect.TypeFor[Validatable]())
	pipes, fn := b.pipes, e.fn
	return func(c *Ctx) (any, error) {
		var in Req
		p := unsafe.Pointer(&in)
		if err := bd.bind(c, &in, p); err != nil {
			return nil, err
		}
		if sv != nil {
			if errs := sv.validate(p, "", nil); len(errs) > 0 {
				return nil, NewHTTPError(http.StatusBadRequest, errs)
			}
		}
		if selfValidates {
			if err := any(&in).(Validatable).Validate(); err != nil {
				return nil, asBadRequest(err)
			}
		}
		for _, pp := range pipes {
			if err := pp.Transform(c, &in); err != nil {
				return nil, err
			}
		}
		res, err := fn(c, in)
		if err != nil {
			return nil, err
		}
		return res, nil
	}, nil
}

type respondEndpoint[Res any] struct {
	fn func(*Ctx) (Res, error)
}

func (e respondEndpoint[Res]) build(*buildCtx) (CallHandler, error) {
	fn := e.fn
	return func(c *Ctx) (any, error) {
		res, err := fn(c)
		if err != nil {
			return nil, err
		}
		return res, nil
	}, nil
}

func asBadRequest(err error) error {
	if _, ok := err.(*HTTPError); ok {
		return err
	}
	return NewHTTPError(http.StatusBadRequest, []string{err.Error()})
}

// noResult marks handlers that write their own response.
type noResult struct{}

func buildEndpoint(h any, b *buildCtx) (CallHandler, error) {
	switch fn := h.(type) {
	case Endpoint:
		return fn.build(b)
	case func(*Ctx) error:
		return func(c *Ctx) (any, error) { return noResult{}, fn(c) }, nil
	case HandlerFunc:
		return func(c *Ctx) (any, error) { return noResult{}, fn(c) }, nil
	case http.Handler:
		return func(c *Ctx) (any, error) { fn.ServeHTTP(&c.rw, c.Request); return noResult{}, nil }, nil
	case func(http.ResponseWriter, *http.Request):
		return func(c *Ctx) (any, error) { fn(&c.rw, c.Request); return noResult{}, nil }, nil
	case nil:
		return nil, fmt.Errorf("handler is nil")
	}
	return nil, fmt.Errorf("unsupported handler type %T: wrap typed handlers with nexgo.Handle(fn) or nexgo.Respond(fn), or use func(*nexgo.Ctx) error", h)
}

func writeResult(c *Ctx, res any, status int) error {
	if c.rw.wroteHeader {
		return nil
	}
	if status == http.StatusNoContent || status == http.StatusNotModified {
		return c.NoContent(status)
	}
	switch v := res.(type) {
	case noResult:
		return c.NoContent(status)
	case nil:
		return c.NoContent(status)
	case Responder:
		return v.Respond(c, status)
	case string:
		return c.Text(status, v)
	case []byte:
		return c.Blob(status, "application/octet-stream", v)
	}
	return c.JSON(status, res)
}
