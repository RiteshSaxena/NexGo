package nexgo

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// RequestLogger logs one structured line per request.
func RequestLogger() Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			start := time.Now()
			err := next(c)
			status := c.rw.status
			if err != nil && status == 0 {
				status = http.StatusInternalServerError
				var he *HTTPError
				if errors.As(err, &he) {
					status = he.Status
				}
			}
			level := slog.LevelInfo
			if status >= 500 {
				level = slog.LevelError
			}
			c.app.logger.LogAttrs(c.Context(), level, "request",
				slog.String("method", c.Request.Method),
				slog.String("path", c.Request.URL.Path),
				slog.Int("status", status),
				slog.Duration("duration", time.Since(start)),
			)
			return err
		}
	}
}

// RequestID sets X-Request-Id (reusing an incoming one) and stores it under
// c.Get("requestId").
func RequestID() Middleware {
	return func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			id := c.Request.Header.Get("X-Request-Id")
			if id == "" {
				var b [12]byte
				_, _ = rand.Read(b[:])
				id = hex.EncodeToString(b[:])
			}
			c.SetHeader("X-Request-Id", id)
			c.Set("requestId", id)
			return next(c)
		}
	}
}

// CORSOptions configures the CORS middleware.
type CORSOptions struct {
	// Origins allowed to make cross-origin requests. Empty or "*" allows any
	// origin, which cannot be combined with AllowCredentials.
	Origins          []string
	Methods          []string
	Headers          []string
	ExposeHeaders    []string
	AllowCredentials bool
	MaxAge           time.Duration
}

// CORS handles CORS headers and answers preflight requests.
//
// It panics if AllowCredentials is combined with a wildcard origin: echoing
// any origin with credentials would let every website make authenticated
// requests on a user's behalf. List the trusted origins explicitly instead.
func CORS(o CORSOptions) Middleware {
	if len(o.Origins) == 0 {
		o.Origins = []string{"*"}
	}
	if o.AllowCredentials && slices.Contains(o.Origins, "*") {
		panic("nexgo: CORS: AllowCredentials requires explicit Origins, not \"*\"")
	}
	if len(o.Methods) == 0 {
		o.Methods = []string{"GET", "HEAD", "PUT", "PATCH", "POST", "DELETE"}
	}
	any := false
	allowed := map[string]bool{}
	for _, origin := range o.Origins {
		if origin == "*" {
			any = true
		}
		allowed[origin] = true
	}
	methods := strings.Join(o.Methods, ", ")
	headers := strings.Join(o.Headers, ", ")
	expose := strings.Join(o.ExposeHeaders, ", ")
	maxAge := ""
	if o.MaxAge > 0 {
		maxAge = strconv.Itoa(int(o.MaxAge.Seconds()))
	}
	return func(next HandlerFunc) HandlerFunc {
		return func(c *Ctx) error {
			origin := c.Request.Header.Get("Origin")
			if origin == "" {
				return next(c)
			}
			h := c.rw.Header()
			h.Add("Vary", "Origin")
			if !any && !allowed[origin] {
				return next(c)
			}
			if any {
				h.Set("Access-Control-Allow-Origin", "*")
			} else {
				h.Set("Access-Control-Allow-Origin", origin)
			}
			if o.AllowCredentials {
				h.Set("Access-Control-Allow-Credentials", "true")
			}
			if expose != "" {
				h.Set("Access-Control-Expose-Headers", expose)
			}
			if c.Request.Method == http.MethodOptions && c.Request.Header.Get("Access-Control-Request-Method") != "" {
				h.Set("Access-Control-Allow-Methods", methods)
				if headers != "" {
					h.Set("Access-Control-Allow-Headers", headers)
				} else if req := c.Request.Header.Get("Access-Control-Request-Headers"); req != "" {
					h.Set("Access-Control-Allow-Headers", req)
				}
				if maxAge != "" {
					h.Set("Access-Control-Max-Age", maxAge)
				}
				return c.NoContent(http.StatusNoContent)
			}
			return next(c)
		}
	}
}
