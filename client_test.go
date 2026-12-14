package clickambassador

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

// serve starts a server with handler and a client pointed at it with near-zero backoff.
func serve(t *testing.T, handler http.HandlerFunc, opts ...Option) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := NewClient(append([]Option{WithAPIKey("ca_org_test"), WithBaseURL(server.URL)}, opts...)...)
	client.t.backoff = time.Millisecond
	return client
}

func fail(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":{"code":%q,"message":%q,"details":[{"path":"name","message":"Required"}]}}`, code, message)
}

func TestConfigurationFromEnvironmentAndOptions(t *testing.T) {
	t.Setenv("CLICKAMBASSADOR_API_KEY", "ca_cre_env")
	t.Setenv("CLICKAMBASSADOR_BASE_URL", "https://example.test/")
	c := NewClient()
	if c.t.apiKey != "ca_cre_env" || c.t.baseURL != "https://example.test" {
		t.Errorf("environment not read: %q %q", c.t.apiKey, c.t.baseURL)
	}
	c = NewClient(WithAPIKey("ca_org_arg"), WithBaseURL("https://other.test"))
	if c.t.apiKey != "ca_org_arg" || c.t.baseURL != "https://other.test" {
		t.Errorf("options must win over the environment: %q %q", c.t.apiKey, c.t.baseURL)
	}
	t.Setenv("CLICKAMBASSADOR_BASE_URL", "")
	if c = NewClient(); c.t.baseURL != "https://clickambassador.com" {
		t.Errorf("default base URL: %q", c.t.baseURL)
	}
}

func TestReadsRetryOn429And5xxHonouringRetryAfter(t *testing.T) {
	calls := 0
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch calls {
		case 1:
			w.Header().Set("Retry-After", "0")
			fail(w, 429, "rate_limited", "slow down")
		case 2:
			w.WriteHeader(502)
			_, _ = io.WriteString(w, "<html>bad gateway</html>")
		default:
			w.Header().Set("RateLimit-Remaining", "597")
			w.Header().Set("X-Request-Id", "req_1")
			_, _ = io.WriteString(w, `{"data":[]}`)
		}
	})
	var res Response
	if _, err := client.Brands.List(context.Background(), WithResponse(&res)); err != nil {
		t.Fatal(err)
	}
	if calls != 3 || res.RateLimit.Remaining != 597 || res.RequestID != "req_1" {
		t.Errorf("calls=%d response=%+v", calls, res)
	}
}

func TestRetriesStopAtTheLimitAndReturnATypedError(t *testing.T) {
	calls := 0
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Cf-Ray", "ray_9")
		w.WriteHeader(503)
	}, WithMaxRetries(1))
	_, err := client.Brands.List(context.Background())
	var apiErr *Error
	if !errors.As(err, &apiErr) || !errors.Is(err, ErrInternal) || apiErr.StatusCode != 503 || apiErr.RequestID != "ray_9" || calls != 2 {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

func TestMutationsCarryOneIdempotencyKeyAcrossRetries(t *testing.T) {
	var keys []string
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Idempotency-Key"))
		if len(keys) == 1 {
			w.WriteHeader(500)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"id":"b1","name":"Acme"}}`)
	})
	brand, err := client.Brands.Create(context.Background(), &BrandsCreateParams{Name: "Acme"})
	if err != nil || brand.Name != "Acme" {
		t.Fatal(brand, err)
	}
	if len(keys) != 2 || keys[0] == "" || keys[0] != keys[1] {
		t.Errorf("want the same generated key twice, got %q", keys)
	}
	keys = nil
	_, _ = client.Brands.Create(context.Background(), &BrandsCreateParams{Name: "Acme"}, WithIdempotencyKey("mine"))
	if keys[0] != "mine" {
		t.Errorf("the caller's key must be used, got %q", keys)
	}
}

func TestErrorsAreTypedAndNotRetried(t *testing.T) {
	for status, c := range map[int]struct {
		code     string
		sentinel error
	}{
		401: {"unauthorized", ErrUnauthorized}, 403: {"forbidden", ErrForbidden}, 404: {"not_found", ErrNotFound},
		409: {"conflict", ErrConflict}, 422: {"invalid", ErrInvalid}, 501: {"unsupported", ErrUnsupported},
	} {
		calls := 0
		client := serve(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			fail(w, status, c.code, "no")
		})
		_, err := client.Brands.Create(context.Background(), &BrandsCreateParams{})
		var apiErr *Error
		if !errors.As(err, &apiErr) || !errors.Is(err, c.sentinel) || calls != 1 {
			t.Errorf("%d: calls=%d err=%v", status, calls, err)
			continue
		}
		if apiErr.StatusCode != status || apiErr.Message != "no" || len(apiErr.Details) != 1 || apiErr.Details[0].Path != "name" {
			t.Errorf("%d: %+v", status, apiErr)
		}
	}
}

func TestNetworkFailuresAreRetriedThenReported(t *testing.T) {
	client := NewClient(WithBaseURL("http://127.0.0.1:1"), WithMaxRetries(1))
	client.t.backoff = time.Millisecond
	_, err := client.Public.Categories.List(context.Background())
	if !IsNetwork(err) {
		t.Errorf("want a network error, got %v", err)
	}
}

func TestDryRun(t *testing.T) {
	calls := 0
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("dry_run") != "true" {
			t.Errorf("dry_run not sent: %s", r.URL)
		}
		w.Header().Set("X-Dry-Run", "true")
		_, _ = io.WriteString(w, `{"data":{"id":"c1"}}`)
	})
	var res Response
	if _, err := client.Campaigns.Publish(context.Background(), "c1", WithDryRun(), WithResponse(&res)); err != nil || !res.DryRun {
		t.Errorf("err=%v dryRun=%v", err, res.DryRun)
	}
	// An operation without dry-run support must never be sent: the server would run it for real.
	if _, err := client.Campaigns.Refund(context.Background(), "c1", WithDryRun()); !errors.Is(err, ErrInvalid) || calls != 1 {
		t.Errorf("calls=%d err=%v", calls, err)
	}
}

func TestEmptyPathParameterIsRefusedBeforeSending(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) { t.Errorf("sent %s", r.URL) })
	if _, err := client.Campaigns.Get(context.Background(), ""); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestIteratorsWalkEveryPaginationShape(t *testing.T) {
	const total = 5
	page := func(w http.ResponseWriter, from, size int, pagination string) {
		var data []map[string]string
		for i := from; i < from+size && i < total; i++ {
			data = append(data, map[string]string{"id": strconv.Itoa(i)})
		}
		raw, _ := json.Marshal(data)
		if data == nil {
			raw = []byte("[]")
		}
		_, _ = fmt.Fprintf(w, `{"data":%s,"pagination":%s}`, raw, pagination)
	}
	requests := 0
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		q := r.URL.Query()
		offset, _ := strconv.Atoi(q.Get("offset"))
		switch r.URL.Path {
		case "/api/v1/campaigns": // limit, offset, total
			page(w, offset, 2, fmt.Sprintf(`{"limit":2,"offset":%d,"total":%d}`, offset, total))
		case "/api/v1/creator/ledger": // limit, offset, hasMore
			page(w, offset, 2, fmt.Sprintf(`{"limit":2,"offset":%d,"hasMore":%t}`, offset, offset+2 < total))
		case "/api/v1/disputes": // limit and offset only
			page(w, offset, 2, fmt.Sprintf(`{"limit":2,"offset":%d}`, offset))
		case "/api/v1/public/campaigns": // page, pageSize, hasMore
			n, _ := strconv.Atoi(q.Get("page"))
			if n == 0 {
				n = 1
			}
			page(w, (n-1)*2, 2, fmt.Sprintf(`{"page":%d,"pageSize":2,"hasMore":%t}`, n, n*2 < total))
		case "/api/v1/creators": // page and pageSize in, limit/offset/total out
			n, _ := strconv.Atoi(q.Get("page"))
			if n == 0 {
				n = 1
			}
			page(w, (n-1)*2, 2, fmt.Sprintf(`{"limit":2,"offset":%d,"total":%d}`, (n-1)*2, total))
		}
	})
	ctx := context.Background()
	count := func(name string, n int, err error) {
		t.Helper()
		if err != nil || n != total || requests != 3 {
			t.Errorf("%s: %d items in %d requests, err %v", name, n, requests, err)
		}
		requests = 0
	}
	a, err := client.Campaigns.ListAll(ctx, nil).Collect()
	count("total", len(a), err)
	b, err := client.Creator.Ledger.ListAll(ctx, nil).Collect()
	count("hasMore", len(b), err)
	c, err := client.Public.Campaigns.ListAll(ctx, nil).Collect()
	count("page", len(c), err)
	d, err := client.Creators.SearchAll(ctx, nil).Collect()
	count("page with total", len(d), err)

	e, err := client.Disputes.ListAll(ctx, nil).Collect() // cannot know the end without asking once more
	if err != nil || len(e) != total || requests != 3 {
		t.Errorf("limit only: %d items in %d requests, err %v", len(e), requests, err)
	}

	// Starting offset is honoured, and All() yields the same items.
	n := 0
	client.Campaigns.ListAll(ctx, &CampaignsListParams{Offset: 4}).All()(func(c CampaignSummary, err error) bool {
		if err != nil || c.ID != "4" {
			t.Errorf("item %+v err %v", c, err)
		}
		n++
		return true
	})
	if n != 1 {
		t.Errorf("want 1 item from offset 4, got %d", n)
	}
}

func TestIteratorReportsTheError(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) { fail(w, 403, "forbidden", "no scope") })
	it := client.Campaigns.ListAll(context.Background(), nil)
	if it.Next() || !errors.Is(it.Err(), ErrForbidden) {
		t.Error(it.Err())
	}
}

func TestRequestBodiesSendNullEmptyListsAndOmitTheRest(t *testing.T) {
	cases := []struct {
		in   any
		want string
	}{
		{CampaignsUpdateParams{}, `{}`},
		{CampaignsUpdateParams{Name: Ptr("New"), Description: Null[string]()}, `{"description":null,"name":"New"}`},
		{CampaignsUpdateParams{Description: Value("Hi")}, `{"description":"Hi"}`},
		{ParticipationsTagsSetParams{}, `{"tags":[]}`},
		{ParticipationsTermsSetParams{}, `{"terms":null}`},
		{InvitationsCreateParams{CampaignID: "c", Target: InvitationsCreateParamsTarget{Kind: "open"}}, `{"campaignId":"c","target":{"kind":"open"}}`},
	}
	for _, c := range cases {
		got, err := json.Marshal(c.in)
		if err != nil || string(got) != c.want {
			t.Errorf("%T: got %s, want %s (err %v)", c.in, got, c.want, err)
		}
	}
}

func TestRequestByOperationID(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" || r.URL.Path != "/api/v1/creator-lists/l1/members/c1" || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("%s %s", r.Method, r.URL)
		}
		_, _ = io.WriteString(w, `{"data":{"added":true}}`)
	})
	var out struct {
		Data map[string]bool `json:"data"`
	}
	err := client.Request(context.Background(), "creator_lists.members.add", &RequestParams{Path: map[string]string{"id": "l1", "creatorId": "c1"}}, &out)
	if err != nil || !out.Data["added"] {
		t.Error(out, err)
	}
	if err := client.Request(context.Background(), "nope.nothing", nil, nil); err == nil {
		t.Error("unknown operation accepted")
	}
}

func TestPerCallCredential(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer cas_secret" {
			t.Errorf("Authorization %q", got)
		}
		w.WriteHeader(202)
		_, _ = io.WriteString(w, `{"data":{}}`)
	})
	if _, err := client.Conversions.Report(context.Background(), nil, WithRequestAPIKey("cas_secret")); err != nil {
		t.Error(err)
	}
}

func TestDeviceLoginSpeaksOAuth(t *testing.T) {
	client := serve(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["audience"] != "creator" {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"invalid_request","error_description":"audience is \"business\" or \"creator\""}`)
			return
		}
		_, _ = io.WriteString(w, `{"device_code":"d","user_code":"ABCD-EFGH","verification_uri":"https://clickambassador.com/device","expires_in":600,"interval":5}`)
	})
	code, err := client.StartDeviceLogin(context.Background(), DeviceLoginParams{ClientName: "test", Audience: "creator", Scopes: []string{"profile:read"}})
	if err != nil || code.UserCode != "ABCD-EFGH" || code.Interval != 5 {
		t.Error(code, err)
	}
	_, err = client.StartDeviceLogin(context.Background(), DeviceLoginParams{Audience: "nobody"})
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.Code != "invalid_request" || apiErr.StatusCode != 400 {
		t.Error(err)
	}
}

func TestTimeReadsBothTimestampForms(t *testing.T) {
	for _, in := range []string{`"2026-01-02T03:04:05.678Z"`, `"2026-01-02 03:04:05.678+00"`} {
		var got Time
		if err := json.Unmarshal([]byte(in), &got); err != nil || got.UTC().Format(time.RFC3339Nano) != "2026-01-02T03:04:05.678Z" {
			t.Errorf("%s: %v %v", in, got, err)
		}
	}
}
