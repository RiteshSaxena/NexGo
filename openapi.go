package nexgo

import (
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"html"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// OpenAPI 3.1 generation. Everything is derived at startup from what NexGo
// already knows about each route: its path, its typed input (param, query and
// header fields, JSON body, validate rules) and its result type and status.
// The spec is rendered once; serving it is a byte copy.

// OpenAPIOptions configures the generated document and where it is served.
type OpenAPIOptions struct {
	Title       string   // default "API"
	Version     string   // default "0.0.0"
	Description string   // Markdown, shown at the top of the docs page
	Servers     []string // base URLs, such as "https://api.example.com"

	// SpecPath serves the JSON document. Default "/openapi.json"; "-" disables.
	SpecPath string
	// DocsPath serves an interactive docs page. Default "/docs"; "-" disables.
	DocsPath string
	// DocsScriptURL and DocsStyleURL locate Swagger UI. Defaults load
	// swagger-ui-dist 5 from jsDelivr; point them at your own copy for
	// offline use or a strict Content-Security-Policy.
	// The defaults are pinned to an exact version and loaded with
	// Subresource Integrity, so a compromised CDN can't change them.
	DocsScriptURL string
	DocsStyleURL  string

	// SecuritySchemes declares the available schemes by name.
	SecuritySchemes map[string]SecurityScheme
	// Security names the schemes every operation requires, unless a route
	// says otherwise with the Security option.
	Security []string
}

// SecurityScheme is an OpenAPI security scheme. Use BearerAuth or
// APIKeyAuth for the common cases.
type SecurityScheme struct {
	Type         string `json:"type"`                   // "http", "apiKey", "oauth2", "openIdConnect"
	Scheme       string `json:"scheme,omitempty"`       // for "http": "bearer", "basic"
	BearerFormat string `json:"bearerFormat,omitempty"` // such as "JWT"
	In           string `json:"in,omitempty"`           // for "apiKey": "header", "query", "cookie"
	Name         string `json:"name,omitempty"`         // for "apiKey": the header, query or cookie name
	Description  string `json:"description,omitempty"`
	// OpenIDConnectURL is used with Type "openIdConnect".
	OpenIDConnectURL string `json:"openIdConnectUrl,omitempty"`
}

// BearerAuth is an HTTP bearer token scheme (Authorization: Bearer ...).
func BearerAuth(format string) SecurityScheme {
	return SecurityScheme{Type: "http", Scheme: "bearer", BearerFormat: format}
}

// APIKeyAuth is an API key sent in a header, query parameter or cookie.
func APIKeyAuth(in, name string) SecurityScheme {
	return SecurityScheme{Type: "apiKey", In: in, Name: name}
}

// OpenAPISecurity is implemented by guards that enforce a security scheme.
// Every route the guard protects documents that requirement, with no extra
// route options:
//
//	func (g *AuthGuard) OpenAPISecurity() string { return "bearer" }
type OpenAPISecurity interface {
	OpenAPISecurity() string
}

// WithOpenAPI generates an OpenAPI 3.1 document during Init and serves it,
// with an interactive docs page. The paths are used as given: the global
// prefix is not added. Both routes run through global middleware, guards,
// interceptors and filters like any other route. Generation errors (such as
// an unknown security scheme) are returned from Init.
func WithOpenAPI(opts OpenAPIOptions) Option {
	return func(a *App) { a.openapiOpts = &opts }
}

// OpenAPI returns the generated OpenAPI 3.1 document as JSON. It runs Init
// if needed and works without WithOpenAPI (using default options), so a
// program can write the spec to a file:
//
//	spec, err := app.OpenAPI()
//	os.WriteFile("openapi.json", spec, 0o644)
//
// It can also be called from an OnApplicationBootstrap hook: routes are
// compiled by then.
func (a *App) OpenAPI() ([]byte, error) {
	if !a.routesReady.Load() {
		if err := a.Init(); err != nil {
			return nil, err
		}
	}
	return a.generateSpec()
}

func (a *App) generateSpec() ([]byte, error) {
	a.specOnce.Do(func() {
		opts := OpenAPIOptions{}
		if a.openapiOpts != nil {
			opts = *a.openapiOpts
		}
		a.spec, a.specErr = generateOpenAPI(a.docs, opts, a.validationStatus)
	})
	return a.spec, a.specErr
}

// Route documentation options.

// Summary sets the operation's one-line summary.
func Summary(s string) RouteOption { return func(c *routeConfig) { c.doc.summary = s } }

// Description sets the operation's longer description (Markdown).
func Description(s string) RouteOption { return func(c *routeConfig) { c.doc.description = s } }

// Tags groups the operation in the docs. By default operations are tagged
// with their controller's name, without a "Controller" suffix.
func Tags(tags ...string) RouteOption { return func(c *routeConfig) { c.doc.tags = tags } }

// OperationID sets the operation ID used by client generators. The default
// is derived from the method and path, such as "getUsersById".
func OperationID(id string) RouteOption { return func(c *routeConfig) { c.doc.operationID = id } }

// Deprecated marks the operation as deprecated.
func Deprecated() RouteOption { return func(c *routeConfig) { c.doc.deprecated = true } }

// Hidden leaves the route out of the OpenAPI document.
func Hidden() RouteOption { return func(c *routeConfig) { c.doc.hidden = true } }

// Security sets the security schemes this route requires, replacing the
// defaults from OpenAPIOptions.Security and from guards. With no names the
// route is documented as public.
func Security(schemes ...string) RouteOption {
	return func(c *routeConfig) { c.doc.security = &schemes }
}

// Returns documents an additional response: its status and a value of its
// body type (nil for no body), such as Returns(404, nexgo.ErrorBody{}).
func Returns(status int, body any) RouteOption {
	return func(c *routeConfig) {
		c.doc.responses = append(c.doc.responses, docResponse{status: status, typ: reflect.TypeOf(body)})
	}
}

// ErrorBody is the shape of NexGo's default error response, for use with
// Returns. Message is a string, or a list of strings for validation errors.
type ErrorBody struct {
	StatusCode int    `json:"statusCode"`
	Message    any    `json:"message"`
	Error      string `json:"error"`
}

type routeDoc struct {
	summary, description, operationID string
	tags                              []string
	deprecated, hidden                bool
	security                          *[]string
	responses                         []docResponse
}

type docResponse struct {
	status int
	typ    reflect.Type
}

// docRoute is what compileRoute records for each route.
type docRoute struct {
	method, path string
	controller   string
	in, out      reflect.Type // nil when unknown (raw handlers)
	raw          bool
	status       int
	guarded      bool
	security     *[]string // nil: inherit the document default
	doc          routeDoc
}

// endpointTypes exposes a typed endpoint's input and result types.
type endpointTypes interface {
	types() (in, out reflect.Type)
}

func (typedEndpoint[Req, Res]) types() (reflect.Type, reflect.Type) {
	return reflect.TypeFor[Req](), reflect.TypeFor[Res]()
}

func (respondEndpoint[Res]) types() (reflect.Type, reflect.Type) {
	return nil, reflect.TypeFor[Res]()
}

// --- Document model. Only what NexGo emits; field order follows the spec.

type oaDoc struct {
	OpenAPI    string                `json:"openapi"`
	Info       oaInfo                `json:"info"`
	Servers    []oaServer            `json:"servers,omitempty"`
	Security   []map[string][]string `json:"security,omitzero"`
	Tags       []oaTag               `json:"tags,omitempty"`
	Paths      map[string]*oaPath    `json:"paths"`
	Components oaComponents          `json:"components,omitzero"`
}

type oaInfo struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

type oaServer struct {
	URL string `json:"url"`
}

type oaTag struct {
	Name string `json:"name"`
}

type oaComponents struct {
	Schemas         map[string]*Schema        `json:"schemas,omitempty"`
	SecuritySchemes map[string]SecurityScheme `json:"securitySchemes,omitempty"`
}

type oaPath struct {
	Get     *oaOperation `json:"get,omitempty"`
	Put     *oaOperation `json:"put,omitempty"`
	Post    *oaOperation `json:"post,omitempty"`
	Delete  *oaOperation `json:"delete,omitempty"`
	Options *oaOperation `json:"options,omitempty"`
	Head    *oaOperation `json:"head,omitempty"`
	Patch   *oaOperation `json:"patch,omitempty"`
}

func (p *oaPath) set(method string, op *oaOperation) {
	switch method {
	case http.MethodGet:
		p.Get = op
	case http.MethodPut:
		p.Put = op
	case http.MethodPost:
		p.Post = op
	case http.MethodDelete:
		p.Delete = op
	case http.MethodOptions:
		p.Options = op
	case http.MethodHead:
		p.Head = op
	case http.MethodPatch:
		p.Patch = op
	}
}

type oaOperation struct {
	Tags        []string               `json:"tags,omitempty"`
	Summary     string                 `json:"summary,omitempty"`
	Description string                 `json:"description,omitempty"`
	OperationID string                 `json:"operationId"`
	Parameters  []oaParameter          `json:"parameters,omitempty"`
	RequestBody *oaRequestBody         `json:"requestBody,omitempty"`
	Responses   map[string]*oaResponse `json:"responses"`
	Deprecated  bool                   `json:"deprecated,omitzero"`
	Security    *[]map[string][]string `json:"security,omitzero"`
}

type oaParameter struct {
	Name        string  `json:"name"`
	In          string  `json:"in"`
	Description string  `json:"description,omitempty"`
	Required    bool    `json:"required,omitzero"`
	Schema      *Schema `json:"schema"`
}

type oaRequestBody struct {
	Required bool                   `json:"required,omitzero"`
	Content  map[string]oaMediaType `json:"content"`
}

type oaResponse struct {
	Description string                 `json:"description"`
	Content     map[string]oaMediaType `json:"content,omitempty"`
}

type oaMediaType struct {
	Schema *Schema `json:"schema"`
}

// Schema is a JSON Schema (2020-12) object as used by OpenAPI 3.1. It is
// exported so tests and tools can decode the generated document.
type Schema struct {
	Ref                  string    `json:"$ref,omitempty"`
	Type                 string    `json:"type,omitempty"`
	Format               string    `json:"format,omitempty"`
	Description          string    `json:"description,omitempty"`
	Enum                 []any     `json:"enum,omitempty"`
	Default              any       `json:"default,omitempty"`
	Minimum              *float64  `json:"minimum,omitempty"`
	Maximum              *float64  `json:"maximum,omitempty"`
	MinLength            *int      `json:"minLength,omitempty"`
	MaxLength            *int      `json:"maxLength,omitempty"`
	Pattern              string    `json:"pattern,omitempty"`
	Items                *Schema   `json:"items,omitempty"`
	MinItems             *int      `json:"minItems,omitempty"`
	MaxItems             *int      `json:"maxItems,omitempty"`
	Properties           Props     `json:"properties,omitzero"`
	Required             []string  `json:"required,omitzero"`
	AdditionalProperties *Schema   `json:"additionalProperties,omitempty"`
	OneOf                []*Schema `json:"oneOf,omitempty"`
}

// Props are schema properties in Go field order (JSON objects are unordered,
// but docs read better in declaration order).
type Props []Prop

// Prop is one named property.
type Prop struct {
	Name   string
	Schema *Schema
}

// MarshalJSONTo writes the properties as an object, keeping their order.
func (ps Props) MarshalJSONTo(enc *jsontext.Encoder) error {
	if err := enc.WriteToken(jsontext.BeginObject); err != nil {
		return err
	}
	for _, p := range ps {
		if err := enc.WriteToken(jsontext.String(p.Name)); err != nil {
			return err
		}
		if err := json.MarshalEncode(enc, p.Schema); err != nil {
			return err
		}
	}
	return enc.WriteToken(jsontext.EndObject)
}

// UnmarshalJSONFrom reads an object into ordered properties.
func (ps *Props) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	if tok, err := dec.ReadToken(); err != nil {
		return err
	} else if tok.Kind() != '{' {
		return fmt.Errorf("properties: expected an object")
	}
	for dec.PeekKind() != '}' {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		name := tok.String() // copy before the decoder moves on
		var s Schema
		if err := json.UnmarshalDecode(dec, &s); err != nil {
			return err
		}
		*ps = append(*ps, Prop{Name: name, Schema: &s})
	}
	_, err := dec.ReadToken()
	return err
}

// --- Generation.

func generateOpenAPI(routes []docRoute, opts OpenAPIOptions, validationStatus int) ([]byte, error) {
	doc := &oaDoc{
		OpenAPI: "3.1.0",
		Info:    oaInfo{Title: or(opts.Title, "API"), Version: or(opts.Version, "0.0.0"), Description: opts.Description},
		Paths:   map[string]*oaPath{},
	}
	for _, s := range opts.Servers {
		doc.Servers = append(doc.Servers, oaServer{URL: s})
	}
	checkSchemes := func(names []string, where string) error {
		for _, n := range names {
			if _, ok := opts.SecuritySchemes[n]; !ok {
				return fmt.Errorf("nexgo: OpenAPI: %s uses security scheme %q, which is not in OpenAPIOptions.SecuritySchemes", where, n)
			}
		}
		return nil
	}
	if err := checkSchemes(opts.Security, "OpenAPIOptions.Security"); err != nil {
		return nil, err
	}
	if len(opts.Security) > 0 {
		doc.Security = requirement(opts.Security)
	}
	doc.Components.SecuritySchemes = opts.SecuritySchemes

	g := &schemaGen{comps: map[string]*Schema{}, names: map[reflect.Type]string{}, validationStatus: validationStatus}
	opIDs := map[string]int{}
	var tags []string
	for _, rt := range routes {
		if rt.doc.hidden {
			continue
		}
		op, err := g.operation(rt)
		if err != nil {
			return nil, fmt.Errorf("nexgo: OpenAPI: %s %s: %w", rt.method, rt.path, err)
		}
		if rt.security != nil {
			if err := checkSchemes(*rt.security, rt.method+" "+rt.path); err != nil {
				return nil, err
			}
			req := requirement(*rt.security)
			if req == nil {
				req = []map[string][]string{} // explicitly public
			}
			op.Security = &req
		}
		// Operation IDs must be unique.
		if n := opIDs[op.OperationID]; n > 0 {
			opIDs[op.OperationID]++
			op.OperationID += strconv.Itoa(n + 1)
		} else {
			opIDs[op.OperationID] = 1
		}
		for _, t := range op.Tags {
			if !slices.Contains(tags, t) {
				tags = append(tags, t)
			}
		}
		p := oaPathTemplate(rt.path)
		if doc.Paths[p] == nil {
			doc.Paths[p] = &oaPath{}
		}
		doc.Paths[p].set(rt.method, op)
	}
	for _, t := range tags {
		doc.Tags = append(doc.Tags, oaTag{Name: t})
	}
	doc.Components.Schemas = g.comps
	return json.Marshal(doc, json.Deterministic(true))
}

func requirement(names []string) []map[string][]string {
	if len(names) == 0 {
		return nil
	}
	req := map[string][]string{}
	for _, n := range names {
		req[n] = []string{}
	}
	return []map[string][]string{req}
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// oaPathTemplate turns /users/:id and /files/*path into /users/{id} and
// /files/{path}. Like the router, only a ':' or '*' that starts a segment
// marks a parameter: /items:batch is a static path.
func oaPathTemplate(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s != "" && (s[0] == ':' || s[0] == '*') {
			segs[i] = "{" + docParamName(s[1:]) + "}"
		}
	}
	return strings.Join(segs, "/")
}

func pathParamNames(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" && (s[0] == ':' || s[0] == '*') {
			out = append(out, docParamName(s[1:]))
		}
	}
	return out
}

// docParamName names an anonymous wildcard ("*" or "") "wildcard", both in
// path templates and when an input binds it with param:"*".
func docParamName(name string) string {
	if name == "" || name == "*" {
		return "wildcard"
	}
	return name
}

func (g *schemaGen) operation(rt docRoute) (*oaOperation, error) {
	op := &oaOperation{
		Summary:     rt.doc.summary,
		Description: rt.doc.description,
		OperationID: or(rt.doc.operationID, defaultOperationID(rt.method, rt.path)),
		Deprecated:  rt.doc.deprecated,
		Tags:        rt.doc.tags,
		Responses:   map[string]*oaResponse{},
	}
	if len(op.Tags) == 0 {
		if t := controllerTag(rt.controller); t != "" {
			op.Tags = []string{t}
		}
	}

	// Parameters from the input struct, then any path params it doesn't bind.
	seen := map[string]bool{}
	hasInput := false
	if rt.in != nil && rt.in.Kind() == reflect.Struct {
		g.params(rt.in, op, seen)
		hasInput = len(op.Parameters) > 0
		if body := g.bodySchema(rt.in); body != nil {
			hasInput = true
			op.RequestBody = &oaRequestBody{
				Required: g.bodyRequired(rt.in),
				Content:  map[string]oaMediaType{"application/json": {Schema: body}},
			}
		}
	}
	for _, name := range pathParamNames(rt.path) {
		if !seen["path:"+name] {
			op.Parameters = append(op.Parameters, oaParameter{Name: name, In: "path", Required: true, Schema: &Schema{Type: "string"}})
		}
	}

	// The success response.
	status := strconv.Itoa(rt.status)
	op.Responses[status] = g.response(rt.status, rt.out, rt.raw)
	if hasInput {
		op.Responses["400"] = g.errorResponse(http.StatusBadRequest)
		if s := g.validationStatus; s != 0 && s != http.StatusBadRequest {
			op.Responses[strconv.Itoa(s)] = g.errorResponse(s)
		}
	}
	if rt.guarded {
		op.Responses["403"] = g.errorResponse(http.StatusForbidden)
	}
	for _, r := range rt.doc.responses {
		if r.typ == reflect.TypeFor[ErrorBody]() {
			op.Responses[strconv.Itoa(r.status)] = g.errorResponse(r.status)
			continue
		}
		op.Responses[strconv.Itoa(r.status)] = g.response(r.status, r.typ, r.typ == nil)
	}
	return op, nil
}

func (g *schemaGen) response(status int, t reflect.Type, noBody bool) *oaResponse {
	r := &oaResponse{Description: or(http.StatusText(status), "Response")}
	if noBody || t == nil || status == http.StatusNoContent || status == http.StatusNotModified {
		return r
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	switch {
	case base.Implements(reflect.TypeFor[Responder]()) || reflect.PointerTo(base).Implements(reflect.TypeFor[Responder]()):
		return r // writes itself; the shape is unknown
	// Only the exact types: a named string or byte slice, or a pointer to
	// either, is sent as JSON.
	case t == reflect.TypeFor[string]():
		r.Content = map[string]oaMediaType{"text/plain": {Schema: &Schema{Type: "string"}}}
	case t == reflect.TypeFor[[]byte]():
		r.Content = map[string]oaMediaType{"application/octet-stream": {Schema: &Schema{Type: "string", Format: "binary"}}}
	default:
		r.Content = map[string]oaMediaType{"application/json": {Schema: g.schema(base)}}
	}
	return r
}

func (g *schemaGen) errorResponse(status int) *oaResponse {
	if _, ok := g.comps["ErrorBody"]; !ok {
		g.comps["ErrorBody"] = &Schema{
			Type: "object",
			Properties: Props{
				{"statusCode", &Schema{Type: "integer"}},
				{"message", &Schema{OneOf: []*Schema{{Type: "string"}, {Type: "array", Items: &Schema{Type: "string"}}}}},
				{"error", &Schema{Type: "string"}},
			},
			Required: []string{"statusCode", "message", "error"},
		}
		g.names[reflect.TypeFor[ErrorBody]()] = "ErrorBody"
	}
	return &oaResponse{
		Description: or(http.StatusText(status), "Error"),
		Content:     map[string]oaMediaType{"application/json": {Schema: &Schema{Ref: "#/components/schemas/ErrorBody"}}},
	}
}

func defaultOperationID(method, path string) string {
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	for _, seg := range strings.Split(path, "/") {
		if seg == "" {
			continue
		}
		if seg[0] == ':' || seg[0] == '*' {
			b.WriteString("By")
			seg = or(seg[1:], "wildcard")
		}
		b.WriteString(pascal(seg))
	}
	return b.String()
}

// pascal turns "user-settings" or "user_settings" into "UserSettings".
func pascal(s string) string {
	var b strings.Builder
	up := true
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			up = true
			continue
		}
		if up {
			r = unicode.ToUpper(r)
			up = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// controllerTag turns "*users.UsersController" into "Users".
func controllerTag(name string) string {
	name = strings.TrimLeft(name, "*")
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSuffix(name, "Controller")
	if name == "" || !unicode.IsUpper(rune(name[0])) {
		return "" // unexported or anonymous types make poor tags
	}
	return name
}

// --- Schemas.

type schemaGen struct {
	comps            map[string]*Schema
	names            map[reflect.Type]string
	validationStatus int // documented next to 400 when it differs
}

var (
	timeType          = reflect.TypeFor[time.Time]()
	textMarshalerType = reflect.TypeFor[encoding.TextMarshaler]()
	jsonMarshalerType = reflect.TypeFor[json.Marshaler]()
	jsonMarshalerTo   = reflect.TypeFor[json.MarshalerTo]()
)

var compNameRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// componentName names a type's schema, disambiguating same-named types from
// different packages and sanitizing generic instantiations.
func (g *schemaGen) componentName(t reflect.Type) string {
	if n, ok := g.names[t]; ok {
		return n
	}
	base := compNameRe.ReplaceAllString(t.Name(), "_")
	base = strings.Trim(base, "_")
	name := base
	for i := 2; ; i++ {
		if _, taken := g.comps[name]; !taken {
			break
		}
		name = base + strconv.Itoa(i)
	}
	g.names[t] = name
	return name
}

// schema returns a schema for t: a $ref for named structs, inline otherwise.
func (g *schemaGen) schema(t reflect.Type) *Schema {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if l := optionalLayout(t); l != nil {
		return nullable(g.schema(l.elem))
	}
	switch {
	case t == timeType:
		return &Schema{Type: "string", Format: "date-time"}
	case t == durationType:
		return &Schema{Type: "string", Format: "duration"}
	case t.Implements(jsonMarshalerType) || t.Implements(jsonMarshalerTo) ||
		reflect.PointerTo(t).Implements(jsonMarshalerType) || reflect.PointerTo(t).Implements(jsonMarshalerTo):
		return &Schema{} // custom encoding: any value
	case t.Implements(textMarshalerType) || reflect.PointerTo(t).Implements(textMarshalerType):
		return &Schema{Type: "string"}
	}
	switch t.Kind() {
	case reflect.Bool:
		return &Schema{Type: "boolean"}
	case reflect.Int8, reflect.Int16, reflect.Int32:
		return &Schema{Type: "integer", Format: "int32"}
	case reflect.Int, reflect.Int64:
		return &Schema{Type: "integer", Format: "int64"}
	case reflect.Uint8, reflect.Uint16, reflect.Uint32:
		return &Schema{Type: "integer", Format: "int32", Minimum: ptr(0.0)}
	case reflect.Uint, reflect.Uint64, reflect.Uintptr:
		return &Schema{Type: "integer", Format: "int64", Minimum: ptr(0.0)}
	case reflect.Float32:
		return &Schema{Type: "number", Format: "float"}
	case reflect.Float64:
		return &Schema{Type: "number", Format: "double"}
	case reflect.String:
		return &Schema{Type: "string"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && t.Kind() == reflect.Slice {
			return &Schema{Type: "string", Format: "byte"}
		}
		s := &Schema{Type: "array", Items: g.schema(t.Elem())}
		if t.Kind() == reflect.Array {
			s.MinItems, s.MaxItems = ptr(t.Len()), ptr(t.Len())
		}
		return s
	case reflect.Map:
		return &Schema{Type: "object", AdditionalProperties: g.schema(t.Elem())}
	case reflect.Struct:
		if t.Name() == "" {
			return g.structSchema(t)
		}
		name := g.componentName(t)
		if _, ok := g.comps[name]; !ok {
			g.comps[name] = &Schema{} // placeholder: recursive types refer to it
			*g.comps[name] = *g.structSchema(t)
		}
		return &Schema{Ref: "#/components/schemas/" + name}
	}
	return &Schema{} // interfaces and anything else: any value
}

// structSchema describes the JSON form of a struct, following
// encoding/json/v2's naming and inlining rules. Fields bound from the path,
// query or headers are left out: they never come from or go to the body.
func (g *schemaGen) structSchema(t reflect.Type) *Schema {
	s := &Schema{Type: "object"}
	g.addFields(t, s)
	return s
}

func (g *schemaGen) addFields(t reflect.Type, s *Schema) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if _, _, bound := sourceTag(f); bound {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, opts, _ := strings.Cut(tag, ",")
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		inline := strings.Contains(","+opts+",", ",inline,") ||
			(f.Anonymous && name == "" && ft.Kind() == reflect.Struct && !hasJSONName(tag))
		if inline {
			if ft.Kind() == reflect.Struct {
				g.addFields(ft, s)
			}
			continue
		}
		if !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		if l := optionalLayout(ft); l != nil {
			// Rules describe the value; null is allowed unless required.
			fs := withRules(g.schema(l.elem), f)
			if !hasRule(f, "required") {
				fs = nullable(fs)
			}
			s.Properties = append(s.Properties, Prop{Name: name, Schema: fs})
			if hasRule(f, "required") {
				s.Required = append(s.Required, name)
			}
			continue
		}
		fs := g.schema(f.Type)
		if strings.Contains(","+opts+",", ",string,") {
			switch ft.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
				reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
				reflect.Float32, reflect.Float64:
				fs = &Schema{Type: "string", Format: fs.Type}
			}
		}
		fs = withRules(fs, f)
		s.Properties = append(s.Properties, Prop{Name: name, Schema: fs})
		if hasRule(f, "required") {
			s.Required = append(s.Required, name)
		}
	}
}

// nullable allows null as well as what s describes.
func nullable(s *Schema) *Schema {
	return &Schema{OneOf: []*Schema{s, {Type: "null"}}}
}

func hasJSONName(tag string) bool {
	name, _, _ := strings.Cut(tag, ",")
	return name != ""
}

// bodySchema is the schema for an input struct's JSON body fields, or nil if
// it has none.
func (g *schemaGen) bodySchema(t reflect.Type) *Schema {
	if b, err := compileBinder(t); err != nil || !b.hasBody {
		return nil
	}
	return g.schema(t)
}

func (g *schemaGen) bodyRequired(t reflect.Type) bool {
	required := false
	walkBodyFields(t, func(f reflect.StructField) {
		if hasRule(f, "required") {
			required = true
		}
	})
	return required
}

func walkBodyFields(t reflect.Type, fn func(reflect.StructField)) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		_, _, bound := sourceTag(f)
		if !bound && inlinedStruct(f) {
			walkBodyFields(f.Type, fn)
			continue
		}
		if !bound && f.IsExported() {
			fn(f)
		}
	}
}

// params adds path, query and header parameters from an input struct.
func (g *schemaGen) params(t reflect.Type, op *oaOperation, seen map[string]bool) {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		src, name, ok := sourceTag(f)
		if !ok && inlinedStruct(f) {
			g.params(f.Type, op, seen)
			continue
		}
		if !ok || !f.IsExported() {
			continue
		}
		in := [...]string{srcParam: "path", srcQuery: "query", srcHeader: "header"}[src]
		if in == "header" {
			switch http.CanonicalHeaderKey(name) {
			case "Accept", "Content-Type", "Authorization": // described elsewhere in OpenAPI
				continue
			}
		}
		if in == "path" {
			name = docParamName(name)
		}
		ps := withRules(g.schema(f.Type), f)
		if def := f.Tag.Get("default"); def != "" {
			ps.Default = typedDefault(f.Type, def)
		}
		seen[in+":"+name] = true
		op.Parameters = append(op.Parameters, oaParameter{
			Name:        name,
			In:          in,
			Description: f.Tag.Get("doc"),
			Required:    in == "path" || hasRule(f, "required"),
			Schema:      ps,
		})
	}
}

func typedDefault(t reflect.Type, s string) any {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool:
		if v, err := strconv.ParseBool(s); err == nil {
			return v
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if t != durationType {
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				return v
			}
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if v, err := strconv.ParseUint(s, 10, 64); err == nil {
			return v
		}
	case reflect.Float32, reflect.Float64:
		if v, err := strconv.ParseFloat(s, 64); err == nil {
			return v
		}
	}
	return s
}

func hasRule(f reflect.StructField, name string) bool {
	for _, part := range strings.Split(f.Tag.Get("validate"), ",") {
		if strings.TrimSpace(part) == name {
			return true
		}
	}
	return false
}

// withRules copies validate rules into schema keywords. A $ref can't carry
// sibling constraints usefully in every tool, so refs are left as they are.
func withRules(s *Schema, f reflect.StructField) *Schema {
	if d := f.Tag.Get("doc"); d != "" {
		if s.Ref != "" {
			return &Schema{OneOf: []*Schema{s}, Description: d}
		}
		s.Description = d
	}
	if s.Ref != "" {
		return s
	}
	for _, part := range strings.Split(f.Tag.Get("validate"), ",") {
		rule, arg, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch rule {
		case "min", "max", "len":
			n, err := strconv.ParseFloat(arg, 64)
			if err != nil {
				continue
			}
			switch s.Type {
			case "string":
				if rule != "max" {
					s.MinLength = ptr(int(n))
				}
				if rule != "min" {
					s.MaxLength = ptr(int(n))
				}
			case "array", "object":
				if s.Type == "object" {
					continue // maps: minProperties isn't modelled
				}
				if rule != "max" {
					s.MinItems = ptr(int(n))
				}
				if rule != "min" {
					s.MaxItems = ptr(int(n))
				}
			case "integer", "number":
				if rule != "max" {
					s.Minimum = ptr(n)
				}
				if rule != "min" {
					s.Maximum = ptr(n)
				}
			}
		case "email":
			s.Format = "email"
		case "url":
			s.Format = "uri"
		case "uuid":
			s.Format = "uuid"
		case "datetime":
			switch arg {
			case time.DateOnly:
				s.Format = "date"
			case time.RFC3339, time.RFC3339Nano:
				s.Format = "date-time"
			case time.TimeOnly:
				s.Format = "time"
			}
		case "oneof":
			for _, v := range strings.Fields(arg) {
				if s.Type == "integer" || s.Type == "number" {
					if n, err := strconv.ParseFloat(v, 64); err == nil {
						s.Enum = append(s.Enum, n)
						continue
					}
				}
				s.Enum = append(s.Enum, v)
			}
		}
	}
	return s
}

func ptr[T any](v T) *T { return &v }

// --- Serving.

// Swagger UI, pinned with Subresource Integrity hashes (from jsDelivr's
// package metadata, which publishes base64 SHA-256 digests for SRI).
const (
	swaggerUIScript          = "https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui-bundle.js"
	swaggerUIScriptIntegrity = "sha256-sWTFoiU15A2uCMACcWdKZ+Q37BlQmMVfzt+P+sesPIg="
	swaggerUIStyle           = "https://cdn.jsdelivr.net/npm/swagger-ui-dist@5.36.0/swagger-ui.css"
	swaggerUIStyleIntegrity  = "sha256-frn1oSXkvJs/C3GGm2bRo9fFAfly9T1E75HCrmxb2l4="
)

// mountOpenAPI registers the spec and docs routes as ordinary routes, so
// global middleware, guards, interceptors and filters apply to them.
func (a *App) mountOpenAPI() error {
	opts := *a.openapiOpts
	spec, err := a.generateSpec()
	if err != nil {
		return err
	}
	specPath := or(opts.SpecPath, "/openapi.json")
	docsPath := or(opts.DocsPath, "/docs")
	mount := func(path, contentType string, body []byte) error {
		ct := []string{contentType}[:1:1]
		rd := &routeDef{
			method: http.MethodGet, path: path, absolute: true, group: &Router{},
			handler: func(c *Ctx) error { return c.blob(http.StatusOK, ct, body) },
			cfg:     routeConfig{doc: routeDoc{hidden: true}},
		}
		if err := a.compileRoute(a.root, "nexgo.OpenAPI", rd); err != nil {
			return fmt.Errorf("nexgo: OpenAPI route %s: %w", path, err)
		}
		return nil
	}
	if specPath != "-" {
		if err := mount(specPath, "application/json", spec); err != nil {
			return err
		}
	}
	if docsPath != "-" {
		if specPath == "-" {
			return fmt.Errorf("nexgo: OpenAPI docs page needs SpecPath")
		}
		script, scriptSRI := opts.DocsScriptURL, ""
		if script == "" {
			script, scriptSRI = swaggerUIScript, swaggerUIScriptIntegrity
		}
		style, styleSRI := opts.DocsStyleURL, ""
		if style == "" {
			style, styleSRI = swaggerUIStyle, swaggerUIStyleIntegrity
		}
		if err := mount(docsPath, "text/html; charset=utf-8", docsPage(or(opts.Title, "API"), specPath, script, scriptSRI, style, styleSRI)); err != nil {
			return err
		}
	}
	return nil
}

func docsPage(title, specURL, scriptURL, scriptSRI, styleURL, styleSRI string) []byte {
	sri := func(hash string) string {
		if hash == "" {
			return ""
		}
		return ` integrity="` + hash + `" crossorigin="anonymous"`
	}
	cfg, _ := json.Marshal(map[string]any{"url": specURL, "dom_id": "#docs", "deepLinking": true}, jsontext.EscapeForHTML(true))
	return []byte(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>` + html.EscapeString(title) + `</title>
<link rel="stylesheet" href="` + html.EscapeString(styleURL) + `"` + sri(styleSRI) + `>
</head>
<body>
<div id="docs"></div>
<script src="` + html.EscapeString(scriptURL) + `"` + sri(scriptSRI) + `></script>
<script>window.ui = SwaggerUIBundle(` + string(cfg) + `);</script>
</body>
</html>
`)
}
