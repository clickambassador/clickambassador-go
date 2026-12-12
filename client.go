// Package clickambassador is the official Go SDK for the Click Ambassador API
// (https://clickambassador.com/developers).
//
// One client serves both audiences; the token decides which operations it may call:
//
//   - an organization token (ca_org_...) acts as a member of one organization: campaigns,
//     participations, publications, payouts, creator search (client.Campaigns, client.Creators, ...);
//   - a personal creator token (ca_cre_...) acts as one creator: the marketplace, joining, publishing,
//     earnings and payouts (client.Creator, client.Marketplace, client.Profile, ...);
//   - the public marketplace reads (client.Public) need no token at all.
//
// Every operation of the API is a method, grouped the way operation ids are: campaigns.program.check
// is client.Campaigns.Program.Check. The methods are generated from the API's OpenAPI document
// (openapi/openapi.json); Client.Request reaches any operation by id.
//
// Money is integer cents (int64) next to a currency. Never floats.
package clickambassador

//go:generate go run ./internal/gen

import (
	"net/http"
	"os"
	"strings"
	"time"
)

// Version is the version of this package.
const Version = "0.1.0"

const (
	defaultBaseURL    = "https://clickambassador.com"
	defaultTimeout    = 30 * time.Second
	defaultMaxRetries = 2
)

// Option configures a Client.
type Option func(*transport)

// WithAPIKey sets the token (ca_org_... or ca_cre_...). It wins over CLICKAMBASSADOR_API_KEY.
func WithAPIKey(key string) Option { return func(t *transport) { t.apiKey = key } }

// WithBaseURL sets the API origin. It wins over CLICKAMBASSADOR_BASE_URL.
func WithBaseURL(u string) Option { return func(t *transport) { t.baseURL = u } }

// WithHTTPClient sets the HTTP client. Its Timeout applies to each attempt; WithTimeout is then ignored.
func WithHTTPClient(c *http.Client) Option { return func(t *transport) { t.http = c } }

// WithTimeout sets the timeout of each attempt (default 30 seconds). Use the context for a deadline
// over the whole call including retries.
func WithTimeout(d time.Duration) Option { return func(t *transport) { t.timeout = d } }

// WithMaxRetries sets how many times a failed call is retried (default 2; 0 turns retries off).
// Only 429, 5xx and network failures are retried, and only for reads and for calls that carry an
// Idempotency-Key (every mutating call does).
func WithMaxRetries(n int) Option { return func(t *transport) { t.maxRetries = n } }

// WithUserAgent appends a product token for your application to the User-Agent header.
func WithUserAgent(product string) Option {
	return func(t *transport) { t.userAgent += " " + product }
}

// NewClient returns a client. Without options it reads the token from CLICKAMBASSADOR_API_KEY and the
// origin from CLICKAMBASSADOR_BASE_URL (default https://clickambassador.com). A client without a token
// can call the public operations (client.Public, client.Operations.List).
func NewClient(opts ...Option) *Client {
	t := &transport{
		apiKey:     os.Getenv("CLICKAMBASSADOR_API_KEY"),
		baseURL:    os.Getenv("CLICKAMBASSADOR_BASE_URL"),
		userAgent:  "clickambassador-go/" + Version,
		timeout:    defaultTimeout,
		maxRetries: defaultMaxRetries,
		backoff:    500 * time.Millisecond,
	}
	for _, opt := range opts {
		opt(t)
	}
	if t.baseURL == "" {
		t.baseURL = defaultBaseURL
	}
	t.baseURL = strings.TrimRight(t.baseURL, "/")
	if t.http == nil {
		t.http = &http.Client{Timeout: t.timeout}
	}
	return newClient(t)
}

// RequestOption changes one call.
type RequestOption func(*callOptions)

type callOptions struct {
	idempotencyKey string
	dryRun         bool
	apiKey         string
	accept         string
	response       *Response
	header         http.Header
}

// WithIdempotencyKey sets the Idempotency-Key of a mutating call. Without it the client generates one
// per call, so its own retries are safe; pass your own to make a retry by your program safe too.
func WithIdempotencyKey(key string) RequestOption {
	return func(o *callOptions) { o.idempotencyKey = key }
}

// WithDryRun validates the call and answers as the real one would, changing nothing. Only operations
// whose documentation says "Supports WithDryRun" accept it; on any other the call fails before
// anything is sent.
func WithDryRun() RequestOption { return func(o *callOptions) { o.dryRun = true } }

// WithRequestAPIKey uses another bearer credential for this call, such as a campaign's conversion
// secret (cas_...) for Conversions.Report.
func WithRequestAPIKey(key string) RequestOption { return func(o *callOptions) { o.apiKey = key } }

// WithResponse fills r with the HTTP details of the answer: status, headers, request id, rate limit,
// and whether it was a dry run or an idempotent replay.
func WithResponse(r *Response) RequestOption { return func(o *callOptions) { o.response = r } }

// WithHeader adds a header to the request.
func WithHeader(key, value string) RequestOption {
	return func(o *callOptions) {
		if o.header == nil {
			o.header = http.Header{}
		}
		o.header.Set(key, value)
	}
}

func withAccept(mediaType string) RequestOption {
	return func(o *callOptions) { o.accept = mediaType }
}

// Operation describes one operation of the API, as the OpenAPI document declares it.
type Operation struct {
	ID       string   // dot-case id, for example "campaigns.create"
	Method   string   // HTTP method
	Path     string   // path template, for example "/api/v1/campaigns/{id}"
	Summary  string   // one line
	Audience string   // "business", "creator" or "any"
	Scopes   []string // scopes the token must hold
	Public   bool     // needs no credentials

	Mutates       bool // changes something; carries an Idempotency-Key
	Idempotent    bool // repeating the same input lands on the same state
	Destructive   bool // deletes or irreversibly ends something
	MoneyMovement bool // moves money: also needs money:write and counts against the daily cap
	DryRun        bool // accepts WithDryRun
}

// Operations lists every operation this version of the package knows, sorted by id.
func Operations() []Operation {
	out := make([]Operation, 0, len(operations))
	for _, op := range operations {
		out = append(out, *op)
	}
	sortOperations(out)
	return out
}
