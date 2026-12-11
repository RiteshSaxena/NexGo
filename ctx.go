package xenon

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Context is an alias so lifecycle hooks read naturally.
type Context = context.Context

// Ctx is the per-request context passed to handlers, guards, interceptors and
// filters. It wraps the request, the response and the matched route.
//
// Ctx values are pooled and reused: do not keep a reference to one after the
// handler returns (copy what you need before starting a goroutine).
type Ctx struct {
	Request *http.Request
	rw      responseWriter
	params  params
	route   *route
	app     *App
	query   url.Values
	locals  []local
}

type local struct {
	key string
	val any
}

func (c *Ctx) reset(w http.ResponseWriter, r *http.Request) {
	c.Request = r
	c.rw = responseWriter{ResponseWriter: w}
	c.params.n = 0
	c.route = nil
	c.query = nil
	clear(c.locals)
	c.locals = c.locals[:0]
}

// Response returns the http.ResponseWriter for this request.
func (c *Ctx) Response() http.ResponseWriter { return &c.rw }

// Context returns the request's context.Context (cancelled when the client goes away).
func (c *Ctx) Context() context.Context { return c.Request.Context() }

func (c *Ctx) Method() string { return c.Request.Method }
func (c *Ctx) Path() string   { return c.Request.URL.Path }

// Param returns a path parameter (`/users/:id` -> c.Param("id")).
func (c *Ctx) Param(name string) string { return c.params.get(name) }

// Query returns the first value of a query-string parameter.
func (c *Ctx) Query(name string) string {
	if c.query == nil {
		raw := c.Request.URL.RawQuery
		if raw == "" {
			return ""
		}
		// Fast path: without escapes ('%', '+') or ';' the raw string can be
		// scanned in place, with no parsing and no allocations.
		if !strings.ContainsAny(raw, "%+;") {
			return scanQuery(raw, name)
		}
		c.query = c.Request.URL.Query()
	}
	return c.query.Get(name)
}

// scanQuery finds the first value for key in an unescaped raw query string.
func scanQuery(raw, key string) string {
	v, _, _ := nextQueryValue(raw, key)
	return v
}

// queryAll returns every value for key. Like Query, it scans an unescaped raw
// query in place instead of parsing it into a map; the only allocation is
// the result, sized exactly.
func (c *Ctx) queryAll(key string) []string {
	if c.query == nil {
		raw := c.Request.URL.RawQuery
		if raw == "" {
			return nil
		}
		if !strings.ContainsAny(raw, "%+;") {
			n := 0 // count first so the result is allocated once
			for rest, ok := raw, true; ; n++ {
				if _, rest, ok = nextQueryValue(rest, key); !ok {
					break
				}
			}
			if n == 0 {
				return nil
			}
			out := make([]string, n)
			for i, rest := 0, raw; i < n; i++ {
				out[i], rest, _ = nextQueryValue(rest, key)
			}
			return out
		}
		c.query = c.Request.URL.Query()
	}
	return c.query[key]
}

// nextQueryValue finds the next value for key in an unescaped raw query and
// returns it with the remainder of the query after it.
func nextQueryValue(raw, key string) (val, rest string, ok bool) {
	for raw != "" {
		var pair string
		if i := strings.IndexByte(raw, '&'); i >= 0 {
			pair, raw = raw[:i], raw[i+1:]
		} else {
			pair, raw = raw, ""
		}
		if pair == "" {
			continue // net/url skips empty segments ("a=1&&b=2")
		}
		if k, v, _ := strings.Cut(pair, "="); k == key {
			return v, raw, true
		}
	}
	return "", "", false
}

// QueryValues returns all parsed query-string values.
func (c *Ctx) QueryValues() url.Values {
	if c.query == nil {
		c.query = c.Request.URL.Query()
	}
	return c.query
}

// Header returns a request header.
func (c *Ctx) Header(name string) string { return c.Request.Header.Get(name) }

// SetHeader sets a response header.
func (c *Ctx) SetHeader(name, value string) { c.rw.Header().Set(name, value) }

// Set stores a request-scoped value (e.g. the authenticated user from a guard).
func (c *Ctx) Set(key string, val any) {
	for i := range c.locals {
		if c.locals[i].key == key {
			c.locals[i].val = val
			return
		}
	}
	c.locals = append(c.locals, local{key, val})
}

// Get reads a value stored with Set.
func (c *Ctx) Get(key string) any {
	for i := range c.locals {
		if c.locals[i].key == key {
			return c.locals[i].val
		}
	}
	return nil
}

// Local is a typed Get: user, ok := xenon.Local[*User](c, "user").
func Local[T any](c *Ctx, key string) (T, bool) {
	v, ok := c.Get(key).(T)
	return v, ok
}

// Meta returns route metadata set with xenon.Meta.
// Route-level values override controller-level ones.
func (c *Ctx) Meta(key string) any {
	if c.route == nil {
		return nil
	}
	return c.route.meta[key]
}

// RoutePath returns the matched route pattern, e.g. "/users/:id".
func (c *Ctx) RoutePath() string {
	if c.route == nil {
		return ""
	}
	return c.route.path
}

// Written reports whether the response has been started.
func (c *Ctx) Written() bool { return c.rw.wroteHeader }

// StatusCode returns the status written so far (0 if nothing written yet).
func (c *Ctx) StatusCode() int { return c.rw.status }

// Bind decodes the JSON request body into v. The route's body limit
// (WithMaxBodySize / BodyLimit) applies.
func (c *Ctx) Bind(v any) error {
	body := c.Request.Body
	if body == nil || body == http.NoBody {
		return BadRequest("request body is required")
	}
	var err error
	if c.app.strictBody {
		err = json.UnmarshalRead(body, v, strictDecode)
	} else {
		err = c.app.codec.Decode(body, v)
	}
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return NewHTTPError(http.StatusRequestEntityTooLarge, "")
		}
		if c.app.strictBody && errors.Is(err, json.ErrUnknownName) {
			return unknownField(err, c.app.validationStatus)
		}
		return BadRequest("invalid JSON body").WithCause(err)
	}
	return nil
}

var strictDecode = json.RejectUnknownMembers(true)

// unknownField turns encoding/json's unknown-name error into a
// ValidationError naming the key as a dotted path ("items.0.colour").
func unknownField(err error, status int) error {
	field := "body"
	var se *json.SemanticError
	if errors.As(err, &se) && se.JSONPointer != "" {
		field = strings.Join(slices.Collect(se.JSONPointer.Tokens()), ".")
	}
	return &ValidationError{Status: status, Errors: []FieldError{{
		Field: field, Rule: "unknown", Message: field + " is not an allowed field",
	}}}
}

var bufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

// JSON writes v as JSON with the given status.
func (c *Ctx) JSON(status int, v any) error {
	buf := bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	if err := c.app.codec.Encode(buf, v); err != nil {
		putBuf(buf)
		return err
	}
	err := c.blob(status, jsonContentType, buf.Bytes())
	putBuf(buf)
	return err
}

// Shared, full-capacity header values: assigning them never allocates, and an
// append by user code copies instead of mutating the shared array.
var (
	jsonContentType = []string{"application/json; charset=utf-8"}[:1:1]
	textPlain       = []string{"text/plain; charset=utf-8"}[:1:1]
)

func putBuf(b *bytes.Buffer) {
	if b.Cap() <= 64<<10 { // don't let one huge response pin memory
		bufPool.Put(b)
	}
}

// Text writes a plain-text response.
func (c *Ctx) Text(status int, s string) error {
	h := c.rw.Header()
	h["Content-Type"] = textPlain
	c.rw.WriteHeader(status)
	_, err := io.WriteString(&c.rw, s)
	return err
}

// Blob writes raw bytes with a content type.
func (c *Ctx) Blob(status int, contentType string, b []byte) error {
	return c.blob(status, []string{contentType}, b)
}

// chunkingThreshold matches net/http's buffer: smaller bodies get a
// Content-Length automatically, larger ones would be sent chunked.
const chunkingThreshold = 2048

func (c *Ctx) blob(status int, contentType []string, b []byte) error {
	h := c.rw.Header()
	h["Content-Type"] = contentType
	if len(b) > chunkingThreshold && h["Content-Length"] == nil {
		h["Content-Length"] = []string{strconv.Itoa(len(b))}
	}
	c.rw.WriteHeader(status)
	_, err := c.rw.Write(b)
	return err
}

// NoContent writes only a status code.
func (c *Ctx) NoContent(status int) error {
	c.rw.WriteHeader(status)
	return nil
}

// Redirect sends a redirect.
func (c *Ctx) Redirect(status int, location string) error {
	http.Redirect(&c.rw, c.Request, location, status)
	return nil
}

// responseWriter records status and size so interceptors and loggers can see them.
type responseWriter struct {
	http.ResponseWriter
	status      int
	size        int64
	wroteHeader bool
}

func (w *responseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.status, w.wroteHeader = code, true
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.size += int64(n)
	return n, err
}

// WriteString avoids a []byte conversion when the underlying writer supports it.
func (w *responseWriter) WriteString(s string) (int, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	n, err := io.WriteString(w.ResponseWriter, s)
	w.size += int64(n)
	return n, err
}

func (w *responseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack lets WebSocket and other connection-upgrading libraries take over
// the connection.
func (w *responseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("xenon: response writer cannot hijack: %w", http.ErrNotSupported)
	}
	conn, rw, err := hj.Hijack()
	if err == nil {
		w.wroteHeader = true // the connection is no longer Xenon's to write to
		if w.status == 0 {
			w.status = http.StatusSwitchingProtocols
		}
	}
	return conn, rw, err
}

// ReadFrom keeps net/http's sendfile/splice fast path for io.Copy and
// http.ServeContent.
func (w *responseWriter) ReadFrom(r io.Reader) (int64, error) {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	var n int64
	var err error
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err = rf.ReadFrom(r)
	} else {
		n, err = io.Copy(writerOnly{w.ResponseWriter}, r)
	}
	w.size += n
	return n, err
}

// writerOnly hides ReadFrom so io.Copy doesn't recurse.
type writerOnly struct{ io.Writer }

// Unwrap lets http.ResponseController reach the underlying writer (deadlines, ...).
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
