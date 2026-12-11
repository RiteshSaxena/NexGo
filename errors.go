package xenon

import (
	"fmt"
	"net/http"
	"strings"
)

// HTTPError is an error with an HTTP status. Return one from a handler, guard,
// interceptor or pipe and the default exception filter turns it into:
//
//	{"statusCode":404,"message":"user not found","error":"Not Found"}
type HTTPError struct {
	Status  int
	Message any // string, or []string for validation errors
	cause   error
}

// Error returns the status and message, and the cause if there is one.
func (e *HTTPError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%d %v: %v", e.Status, e.Message, e.cause)
	}
	return fmt.Sprintf("%d %v", e.Status, e.Message)
}

// Unwrap returns the cause set with WithCause, if any.
func (e *HTTPError) Unwrap() error { return e.cause }

// WithCause attaches an underlying error (logged, never sent to the client).
func (e *HTTPError) WithCause(err error) *HTTPError {
	e.cause = err
	return e
}

// NewHTTPError builds an HTTPError. An empty message defaults to the status text.
func NewHTTPError(status int, message any) *HTTPError {
	if s, ok := message.(string); ok && s == "" {
		message = http.StatusText(status)
	}
	return &HTTPError{Status: status, Message: message}
}

// BadRequest returns a 400 HTTPError.
func BadRequest(msg string) *HTTPError { return NewHTTPError(http.StatusBadRequest, msg) }

// Unauthorized returns a 401 HTTPError.
func Unauthorized(msg string) *HTTPError { return NewHTTPError(http.StatusUnauthorized, msg) }

// Forbidden returns a 403 HTTPError.
func Forbidden(msg string) *HTTPError { return NewHTTPError(http.StatusForbidden, msg) }

// NotFound returns a 404 HTTPError.
func NotFound(msg string) *HTTPError { return NewHTTPError(http.StatusNotFound, msg) }

// Conflict returns a 409 HTTPError.
func Conflict(msg string) *HTTPError { return NewHTTPError(http.StatusConflict, msg) }

// UnprocessableEntity returns a 422 HTTPError.
func UnprocessableEntity(msg string) *HTTPError {
	return NewHTTPError(http.StatusUnprocessableEntity, msg)
}

// TooManyRequests returns a 429 HTTPError.
func TooManyRequests(msg string) *HTTPError { return NewHTTPError(http.StatusTooManyRequests, msg) }

// InternalServerError returns a 500 HTTPError. Its message is sent to the
// client, so keep internal details in the cause (WithCause).
func InternalServerError(msg string) *HTTPError {
	return NewHTTPError(http.StatusInternalServerError, msg)
}

// errorBody is what the default filter serializes.
type errorBody struct {
	StatusCode int    `json:"statusCode"`
	Message    any    `json:"message"`
	Error      string `json:"error"`
}

// FieldError is one failed check on one input field.
type FieldError struct {
	// Field is the path to the field, using its json, param, query or
	// header name: "email", "items.2.qty".
	Field string `json:"field"`
	// In is where the value came from: "path", "query", "header" or
	// "body". It is empty for errors a Validate method creates without
	// setting it.
	In string `json:"in,omitzero"`
	// Rule is the validate rule that failed ("required", "min", "email",
	// "datetime"), or one of:
	//   - "type": a value of the wrong type, in the body or a param, query
	//     or header that can't be converted; Param names the expected type
	//   - "json": a malformed body (Field is empty)
	//   - "unknown": a body key that matches no field (see WithStrictBody)
	//   - "validate": a plain error from a Validate method
	// A Validate method can use any rule name of its own.
	Rule string `json:"rule"`
	// Param is the rule's argument: "5" for min=5, "" for required.
	Param string `json:"param,omitzero"`
	// Message is the human-readable text: the field's `message` tag if it
	// has one, otherwise a default such as "email must be an email".
	Message string `json:"message"`
}

// ValidationError reports input that failed validation, with one FieldError
// per failure. Xenon returns it for failed `validate` rules and, with
// WithStrictBody, for unknown body keys. Return one from a DTO's Validate
// method (or anywhere else) for checks of your own:
//
//	return xenon.NewValidationError(xenon.FieldError{Field: "to", Rule: "after", Message: "to must be after from"})
//
// By default it is sent like any HTTPError:
//
//	{"statusCode":400,"message":["email must be an email"],"error":"Bad Request"}
//
// errors.As finds it as either a *ValidationError or an *HTTPError, so an
// exception filter can send its own format:
//
//	var ve *xenon.ValidationError
//	if errors.As(err, &ve) {
//		return c.JSON(ve.Status, MyErrors{Errors: ve.Errors})
//	}
type ValidationError struct {
	// Status is the response status. Zero means the app's validation status
	// (400, or what WithValidationStatus sets); Xenon fills it in before
	// exception filters run.
	Status int
	Errors []FieldError
	cause  error // the decoder's or converter's error, for logs and errors.Unwrap
}

// Unwrap returns the underlying error, such as the JSON decoder's, if any.
func (e *ValidationError) Unwrap() error { return e.cause }

// NewValidationError returns a ValidationError with the app's validation
// status.
func NewValidationError(errs ...FieldError) *ValidationError {
	return &ValidationError{Errors: errs}
}

// Error joins the messages: "validation failed: a; b".
func (e *ValidationError) Error() string {
	return "validation failed: " + strings.Join(e.Messages(), "; ")
}

// Messages returns the message of every FieldError, in order.
func (e *ValidationError) Messages() []string {
	msgs := make([]string, len(e.Errors))
	for i, f := range e.Errors {
		msgs[i] = f.Message
	}
	return msgs
}

// As lets errors.As treat a ValidationError as an *HTTPError whose Message
// is the list of messages, so code written for HTTPError keeps working.
func (e *ValidationError) As(target any) bool {
	t, ok := target.(**HTTPError)
	if !ok {
		return false
	}
	status := e.Status
	if status == 0 {
		status = http.StatusBadRequest
	}
	*t = &HTTPError{Status: status, Message: e.Messages(), cause: e}
	return true
}
