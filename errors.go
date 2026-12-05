package nexgo

import (
	"fmt"
	"net/http"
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

func (e *HTTPError) Error() string {
	if e.cause != nil {
		return fmt.Sprintf("%d %v: %v", e.Status, e.Message, e.cause)
	}
	return fmt.Sprintf("%d %v", e.Status, e.Message)
}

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

func BadRequest(msg string) *HTTPError   { return NewHTTPError(http.StatusBadRequest, msg) }
func Unauthorized(msg string) *HTTPError { return NewHTTPError(http.StatusUnauthorized, msg) }
func Forbidden(msg string) *HTTPError    { return NewHTTPError(http.StatusForbidden, msg) }
func NotFound(msg string) *HTTPError     { return NewHTTPError(http.StatusNotFound, msg) }
func Conflict(msg string) *HTTPError     { return NewHTTPError(http.StatusConflict, msg) }
func UnprocessableEntity(msg string) *HTTPError {
	return NewHTTPError(http.StatusUnprocessableEntity, msg)
}
func TooManyRequests(msg string) *HTTPError { return NewHTTPError(http.StatusTooManyRequests, msg) }
func InternalServerError(msg string) *HTTPError {
	return NewHTTPError(http.StatusInternalServerError, msg)
}

// errorBody is what the default filter serializes.
type errorBody struct {
	StatusCode int    `json:"statusCode"`
	Message    any    `json:"message"`
	Error      string `json:"error"`
}
