package clickambassador

import (
	"encoding/json"
	"fmt"
	"time"
)

// Ptr returns a pointer to v, for optional fields: Limit: clickambassador.Ptr(int64(50)).
func Ptr[T any](v T) *T { return &v }

// Nullable is a request field the API accepts null for. The zero value leaves the field out of the
// request (unchanged on an update); Value sets it; Null sends null, which clears it.
type Nullable[T any] struct {
	value *T
	set   bool
}

// Value sets a nullable request field.
func Value[T any](v T) Nullable[T] { return Nullable[T]{value: &v, set: true} }

// Null clears a nullable request field: Description: clickambassador.Null[string]().
func Null[T any]() Nullable[T] { return Nullable[T]{set: true} }

// MarshalJSON writes the value, or null.
func (n Nullable[T]) MarshalJSON() ([]byte, error) {
	if n.value == nil {
		return []byte("null"), nil
	}
	return json.Marshal(*n.value)
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func orEmptyMap[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// Time is a timestamp of the API. It is sent as RFC 3339 in UTC and read from RFC 3339 or the
// database's "2006-01-02 15:04:05+00" form.
type Time struct{ time.Time }

// NewTime wraps a time.Time.
func NewTime(t time.Time) Time { return Time{t} }

// MarshalJSON writes RFC 3339 in UTC.
func (t Time) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.UTC().Format(time.RFC3339Nano))
}

// UnmarshalJSON reads a timestamp string; null leaves t unchanged.
func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if string(b) == "null" {
		return nil
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
		if parsed, err := time.Parse(layout, s); err == nil {
			t.Time = parsed
			return nil
		}
	}
	return fmt.Errorf("clickambassador: %q is not a timestamp", s)
}
