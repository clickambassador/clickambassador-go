package clickambassador

import (
	"fmt"
	"time"
)

// ErrorCode is the API's error.code.
type ErrorCode string

// The error codes of the API.
const (
	CodeUnauthorized ErrorCode = "unauthorized" // 401: no token, or one that is unknown, revoked or expired
	CodeForbidden    ErrorCode = "forbidden"    // 403: missing scope, wrong audience, role too low, daily cap reached
	CodeNotFound     ErrorCode = "not_found"    // 404: no such thing, or it belongs to someone else
	CodeInvalid      ErrorCode = "invalid"      // 422: the input fails its schema (see Details) or the domain rejects it
	CodeConflict     ErrorCode = "conflict"     // 409: the state refuses, or an Idempotency-Key was reused for another request
	CodeRateLimited  ErrorCode = "rate_limited" // 429: too many requests this minute
	CodeUnsupported  ErrorCode = "unsupported"  // 501: the platform cannot do it
	CodeInternal     ErrorCode = "internal"     // 500: a bug on the API's side
)

// Sentinels for errors.Is: errors.Is(err, clickambassador.ErrNotFound).
var (
	ErrUnauthorized = &Error{Code: CodeUnauthorized}
	ErrForbidden    = &Error{Code: CodeForbidden}
	ErrNotFound     = &Error{Code: CodeNotFound}
	ErrInvalid      = &Error{Code: CodeInvalid}
	ErrConflict     = &Error{Code: CodeConflict}
	ErrRateLimited  = &Error{Code: CodeRateLimited}
	ErrUnsupported  = &Error{Code: CodeUnsupported}
	ErrInternal     = &Error{Code: CodeInternal}
)

// Error is a failure answered by the API. Get it with errors.As, or compare with errors.Is and the
// Err... sentinels.
type Error struct {
	StatusCode int // HTTP status; 0 when the client refused the call before sending it
	Code       ErrorCode
	Message    string
	Details    []ErrorDetail // which fields failed, for CodeInvalid
	RequestID  string        // X-Request-Id or Cf-Ray of the answer, when present
	RetryAfter time.Duration // from the Retry-After header, when present
}

// ErrorDetail names one input field that failed validation.
type ErrorDetail struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	s := fmt.Sprintf("clickambassador: %s", e.Code)
	if e.StatusCode != 0 {
		s += fmt.Sprintf(" (%d)", e.StatusCode)
	}
	if e.Message != "" {
		s += ": " + e.Message
	}
	for _, d := range e.Details {
		s += fmt.Sprintf("; %s: %s", d.Path, d.Message)
	}
	if e.RequestID != "" {
		s += " [request " + e.RequestID + "]"
	}
	return s
}

// Is makes errors.Is match on the code alone.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}
