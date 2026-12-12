package clickambassador

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type transport struct {
	apiKey     string
	baseURL    string
	userAgent  string
	http       *http.Client
	timeout    time.Duration
	maxRetries int
	backoff    time.Duration // first retry delay; doubled each attempt
}

// Response holds the HTTP details of an answer. See WithResponse.
type Response struct {
	StatusCode int
	Header     http.Header
	// RequestID is the X-Request-Id header, or the edge's Cf-Ray when there is none.
	RequestID string
	// DryRun reports that nothing was changed (X-Dry-Run: true).
	DryRun bool
	// IdempotencyReplayed reports that the answer is the stored result of an earlier call with the same
	// Idempotency-Key.
	IdempotencyReplayed bool
	// RateLimit is zero for operations that are not rate limited per token.
	RateLimit RateLimit
}

// RateLimit is the token's request budget for the current minute.
type RateLimit struct {
	Limit     int
	Remaining int
	Reset     time.Duration // until the current minute ends
}

// RequestParams is the input of Client.Request.
type RequestParams struct {
	Path  map[string]string // values of the {placeholders} in the operation's path
	Query url.Values
	Body  any // marshalled as JSON; nil sends no body
}

// Request runs any operation by its id, for example "campaigns.create". It is the escape hatch for
// operations newer than this package and for inputs the typed methods cannot express. out receives the
// whole JSON response body (the {"data": ...} envelope); pass nil to discard it, or a *[]byte for the
// raw bytes. Retries, idempotency keys and errors behave as in the typed methods.
func (c *Client) Request(ctx context.Context, operationID string, params *RequestParams, out any, opts ...RequestOption) error {
	op, ok := operations[operationID]
	if !ok {
		return fmt.Errorf("clickambassador: unknown operation %q", operationID)
	}
	if params == nil {
		params = &RequestParams{}
	}
	var args []string
	for _, m := range placeholder.FindAllStringSubmatch(op.Path, -1) {
		args = append(args, params.Path[m[1]])
	}
	return c.t.do(ctx, operationID, args, params.Query, params.Body, out, opts)
}

var placeholder = regexp.MustCompile(`\{([^}]+)\}`)

func sortOperations(ops []Operation) {
	sort.Slice(ops, func(i, j int) bool { return ops[i].ID < ops[j].ID })
}

func newIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// do runs one operation: builds the request, retries what is safe to retry, decodes the answer into out.
func (t *transport) do(ctx context.Context, id string, pathArgs []string, query url.Values, body, out any, opts []RequestOption) error {
	op := operations[id]
	var o callOptions
	for _, opt := range opts {
		opt(&o)
	}
	if o.dryRun && !op.DryRun {
		return &Error{Code: CodeInvalid, Message: id + " does not support dry run; nothing was sent"}
	}

	i := 0
	var missing string
	path := placeholder.ReplaceAllStringFunc(op.Path, func(name string) string {
		v := ""
		if i < len(pathArgs) {
			v = pathArgs[i]
		}
		i++
		if v == "" {
			missing = name
		}
		return url.PathEscape(v)
	})
	if missing != "" {
		return &Error{Code: CodeInvalid, Message: id + ": path parameter " + missing + " is empty; nothing was sent"}
	}
	if o.dryRun {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("dry_run", "true")
		query = q
	}
	u := t.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("clickambassador: encoding the body of %s: %w", id, err)
		}
	}
	key := o.idempotencyKey
	if key == "" && op.Mutates {
		key = newIdempotencyKey()
	}
	// Reads are safe to repeat; anything else only with a key that makes the server replay the first result.
	retryable := !op.Mutates || key != ""

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, op.Method, u, bytes.NewReader(payload))
		if err != nil {
			return err
		}
		if payload == nil {
			req.Body, req.ContentLength = nil, 0
		} else {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("User-Agent", t.userAgent)
		req.Header.Set("Accept", "application/json")
		if o.accept != "" {
			req.Header.Set("Accept", o.accept)
		}
		if bearer := firstNonEmpty(o.apiKey, t.apiKey); bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		for k, v := range o.header {
			req.Header[k] = v
		}

		res, err := t.http.Do(req)
		var apiErr *Error
		if err == nil {
			var raw []byte
			raw, err = io.ReadAll(res.Body)
			_ = res.Body.Close()
			if err == nil {
				if o.response != nil {
					*o.response = describe(res)
				}
				if res.StatusCode < 300 {
					return decode(id, raw, out)
				}
				apiErr = parseError(res, raw)
				err = apiErr
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		transient := apiErr == nil || apiErr.StatusCode == http.StatusTooManyRequests ||
			(apiErr.StatusCode >= 500 && apiErr.StatusCode != http.StatusNotImplemented)
		if !retryable || !transient || attempt >= t.maxRetries {
			return err
		}
		wait := t.delay(attempt)
		if apiErr != nil && apiErr.RetryAfter > 0 {
			wait = apiErr.RetryAfter
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// delay is exponential backoff with full jitter, capped at 8 seconds.
func (t *transport) delay(attempt int) time.Duration {
	ceiling := math.Min(float64(t.backoff)*math.Pow(2, float64(attempt)), float64(8*time.Second))
	return time.Duration(ceiling/2 + mrand.Float64()*ceiling/2)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func requestID(h http.Header) string {
	return firstNonEmpty(h.Get("X-Request-Id"), h.Get("Cf-Ray"))
}

func describe(res *http.Response) Response {
	r := Response{
		StatusCode:          res.StatusCode,
		Header:              res.Header,
		RequestID:           requestID(res.Header),
		DryRun:              res.Header.Get("X-Dry-Run") == "true",
		IdempotencyReplayed: res.Header.Get("Idempotency-Replayed") == "true",
	}
	r.RateLimit.Limit, _ = strconv.Atoi(res.Header.Get("RateLimit-Limit"))
	r.RateLimit.Remaining, _ = strconv.Atoi(res.Header.Get("RateLimit-Remaining"))
	reset, _ := strconv.Atoi(res.Header.Get("RateLimit-Reset"))
	r.RateLimit.Reset = time.Duration(reset) * time.Second
	return r
}

func decode(id string, raw []byte, out any) error {
	switch out := out.(type) {
	case nil:
		return nil
	case *[]byte:
		*out = raw
		return nil
	default:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("clickambassador: decoding the answer of %s: %w", id, err)
		}
		return nil
	}
}

func retryAfter(h http.Header) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if secs, err := strconv.Atoi(v); err == nil {
		return time.Duration(secs) * time.Second
	}
	if at, err := http.ParseTime(v); err == nil {
		return time.Until(at)
	}
	return 0
}

func parseError(res *http.Response, raw []byte) *Error {
	e := &Error{StatusCode: res.StatusCode, RequestID: requestID(res.Header), RetryAfter: retryAfter(res.Header)}
	var envelope struct {
		Error struct {
			Code    ErrorCode       `json:"code"`
			Message string          `json:"message"`
			Details json.RawMessage `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &envelope) == nil && envelope.Error.Code != "" {
		e.Code, e.Message = envelope.Error.Code, envelope.Error.Message
		_ = json.Unmarshal(envelope.Error.Details, &e.Details) // details of another shape are left out
		return e
	}
	// Not the API's envelope: a proxy or the edge answered. Classify by status.
	e.Code = codeForStatus(res.StatusCode)
	e.Message = strings.TrimSpace(http.StatusText(res.StatusCode))
	return e
}

func codeForStatus(status int) ErrorCode {
	switch status {
	case 401:
		return CodeUnauthorized
	case 403:
		return CodeForbidden
	case 404:
		return CodeNotFound
	case 409:
		return CodeConflict
	case 422, 400:
		return CodeInvalid
	case 429:
		return CodeRateLimited
	case 501:
		return CodeUnsupported
	}
	return CodeInternal
}

// IsNetwork reports whether err is a failure to reach the API at all (DNS, connection, timeout) and
// not an answer from it.
func IsNetwork(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}
