# Click Ambassador Go SDK

[![CI](https://github.com/clickambassador/clickambassador-go/actions/workflows/ci.yml/badge.svg)](https://github.com/clickambassador/clickambassador-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/clickambassador/clickambassador-go.svg)](https://pkg.go.dev/github.com/clickambassador/clickambassador-go)

The official Go client for the [Click Ambassador API](https://clickambassador.com/developers). Click Ambassador
is a creator-distribution marketplace: businesses run clipping campaigns (paid per verified view) and
ambassador campaigns (paid per referral outcome); creators join, publish, earn and get paid.

Everything the dashboard can do, for a business and for a creator, is an API operation, and every operation
is a typed method here: 206 operations, generated from version 1.0.0 of the API's OpenAPI document
(`clickambassador.APIVersion`). No dependencies beyond the standard library. Go 1.22 or later.

## Install

```sh
go get github.com/clickambassador/clickambassador-go@v0.1.0
```

Go modules are served straight from this repository through the Go module proxy; there is no registry
account and nothing else to publish.

```go
import clickambassador "github.com/clickambassador/clickambassador-go"
```

## Quickstart

Create a token in the dashboard under **Developers** (or with [device login](#device-login)), then:

```sh
export CLICKAMBASSADOR_API_KEY=ca_org_...   # or ca_cre_...
```

The token decides the audience: an **organization token** (`ca_org_...`) acts as a member inside one
organization, a **personal creator token** (`ca_cre_...`) acts as one creator. One client type serves both.

### As a business (organization token)

```go
ctx := context.Background()
client := clickambassador.NewClient() // reads CLICKAMBASSADOR_API_KEY

me, err := client.Me.Get(ctx) // who the token is, its scopes, its daily spending cap
if err != nil {
	log.Fatal(err)
}
fmt.Println(me.Organization.Name, me.Scopes)

// Create a draft campaign. Money is integer cents.
campaign, err := client.Campaigns.Create(ctx, &clickambassador.CampaignsCreateParams{
	Name:        "Spring launch",
	Type:        "clipping",
	BudgetCents: clickambassador.Ptr(int64(500_00)),
})

// Check that it is ready to go live without publishing it.
_, err = client.Campaigns.Publish(ctx, campaign.ID, clickambassador.WithDryRun())

// Every campaign, page by page.
campaigns := client.Campaigns.ListAll(ctx, &clickambassador.CampaignsListParams{Status: "active"})
for campaigns.Next() {
	c := campaigns.Value()
	fmt.Println(c.Name, c.BudgetCents, c.Currency)
}
if err := campaigns.Err(); err != nil {
	log.Fatal(err)
}
```

Runnable: [`examples/business`](examples/business/main.go).

### As a creator (personal token)

```go
client := clickambassador.NewClient(clickambassador.WithAPIKey("ca_cre_..."))

balance, err := client.Creator.Balance.Get(ctx)
fmt.Println(balance.AvailableCents)

// Campaigns open to this creator, then join one.
found, err := client.Marketplace.Campaigns.Search(ctx, &clickambassador.MarketplaceCampaignsSearchParams{
	Type: "clipping", AvailableOnly: clickambassador.Ptr(true),
})
participation, err := client.Creator.Campaigns.Join(ctx, found.Data[0].ID, nil)

// Submit a published video for verification, then ask for a payout.
publication, err := client.Creator.Publications.Submit(ctx, &clickambassador.CreatorPublicationsSubmitParams{ /* ... */ })
payout, err := client.Creator.Payouts.Request(ctx, nil, clickambassador.WithDryRun())
```

Runnable: [`examples/creator`](examples/creator/main.go).

### Public marketplace (no token)

```go
client := clickambassador.NewClient()

page, err := client.Public.Campaigns.List(ctx, &clickambassador.PublicCampaignsListParams{Sort: "newest"})
creator, err := client.Public.Creators.Get(ctx, "some-username")
ops, err := client.Operations.List(ctx, nil) // the machine index of every operation
```

Runnable: [`examples/public`](examples/public/main.go) (`go run ./examples/public`).

## How the surface is laid out

A method's place is its operation id: `campaigns.program.check` is `client.Campaigns.Program.Check`,
`creator.publications.submit` is `client.Creator.Publications.Submit`. Each method's documentation gives the
HTTP route, the audience, the scopes the token needs and its flags. The operation ids are listed at
<https://clickambassador.com/developers/api> and by `clickambassador.Operations()`.

- Path parameters are positional string arguments; query and body fields are one `...Params` struct
  (`nil` is fine when nothing is required).
- A response that is only `{ "data": ... }` returns the data (`*Campaign`, `[]Brand`); one with more next to
  it returns the whole answer (`*CampaignsListResponse` with `Data`, `Pagination`, ...).
- Optional request fields are pointers (`clickambassador.Ptr(v)`). Fields the API accepts `null` for are
  `Nullable[T]`: leave unset to leave unchanged, `clickambassador.Value(v)` to set,
  `clickambassador.Null[string]()` to clear.
- Timestamps are `clickambassador.Time` (a `time.Time`). Money is `int64` cents next to a currency. Never floats.

Anything the typed methods cannot express, or an operation newer than this package, goes through the
escape hatch, with the same retries, idempotency and errors:

```go
var out struct {
	Data clickambassador.Campaign `json:"data"`
}
err := client.Request(ctx, "campaigns.update", &clickambassador.RequestParams{
	Path: map[string]string{"id": id},
	Body: map[string]any{"name": "Renamed"},
}, &out)
```

## Authentication and configuration

| Setting | Environment | Option | Default |
| --- | --- | --- | --- |
| Token | `CLICKAMBASSADOR_API_KEY` | `WithAPIKey` (wins) | none: public operations only |
| Origin | `CLICKAMBASSADOR_BASE_URL` | `WithBaseURL` (wins) | `https://clickambassador.com` |
| Timeout per attempt | | `WithTimeout`, `WithHTTPClient` | 30 seconds |
| Retries | | `WithMaxRetries` | 2 |

Use the `context` for a deadline over a whole call. The client sends `User-Agent: clickambassador-go/<version>`;
`WithUserAgent("my-app/1.0")` appends yours. A client is safe for concurrent use.

`conversions.report` also accepts a campaign's conversion secret:
`client.Conversions.Report(ctx, params, clickambassador.WithRequestAPIKey("cas_..."))`.

### Device login

For a CLI or an agent that has no token yet (RFC 8628): the person approves in a browser at
<https://clickambassador.com/device>.

```go
code, err := client.StartDeviceLogin(ctx, clickambassador.DeviceLoginParams{
	ClientName: "my-cli", Audience: "business", Scopes: []string{"campaigns:read"},
})
fmt.Printf("Open %s and enter %s\n", code.VerificationURI, code.UserCode)
token, err := client.WaitForDeviceToken(ctx, code) // token.AccessToken is shown once: store it safely
```

## Errors

A failure answered by the API is a `*clickambassador.Error` carrying the HTTP status, the API's `code`, the
message, field details for `invalid`, and the request id header when there is one.

```go
_, err := client.Campaigns.Get(ctx, id)
var apiErr *clickambassador.Error
switch {
case errors.Is(err, clickambassador.ErrNotFound):
	// no such campaign, or it belongs to another organization
case errors.As(err, &apiErr):
	log.Printf("%s (%d): %s %v [%s]", apiErr.Code, apiErr.StatusCode, apiErr.Message, apiErr.Details, apiErr.RequestID)
case clickambassador.IsNetwork(err):
	// the API was not reached
}
```

| Sentinel | `code` | Status |
| --- | --- | --- |
| `ErrUnauthorized` | `unauthorized` | 401 |
| `ErrForbidden` | `forbidden` (missing scope, wrong audience, daily cap reached) | 403 |
| `ErrNotFound` | `not_found` | 404 |
| `ErrConflict` | `conflict` | 409 |
| `ErrInvalid` | `invalid` (see `Details`) | 422 |
| `ErrRateLimited` | `rate_limited` | 429 |
| `ErrInternal` | `internal` | 500 |
| `ErrUnsupported` | `unsupported` | 501 |

## Pagination

`List` (or `Search`) returns one page with its `Pagination`. `ListAll` (`SearchAll`) returns an
`*Iter[T]` over every item that fetches pages as it goes, whatever the list's pagination style
(`limit`/`offset` with a total or `hasMore`, or `page`):

```go
it := client.Publications.ListAll(ctx, &clickambassador.PublicationsListParams{CampaignID: id})
for it.Next() {
	p := it.Value()
}
if err := it.Err(); err != nil { /* ... */ }

all, err := client.Orders.ListAll(ctx, nil).Collect()        // everything in one slice
for order, err := range client.Orders.ListAll(ctx, nil).All() { /* Go 1.23+ */ }
```

## Retries and idempotency

Every mutating call carries an `Idempotency-Key`: the client generates one per call, or uses yours
(`clickambassador.WithIdempotencyKey(key)`). The API replays the first result for 24 hours when it sees the
key again, and answers 409 if the key is reused for a different request.

The client retries on 429, on 5xx (not 501) and on network failures, with exponential backoff and jitter,
honouring `Retry-After`, up to `WithMaxRetries` times (default 2). Only reads and calls carrying an
Idempotency-Key are retried, so a retry never acts twice. To make a retry by *your* program safe (after a
crash, say), pass your own stable key.

Rate limit: 600 requests a minute per token. `clickambassador.WithResponse(&res)` exposes `res.RateLimit`,
`res.RequestID`, `res.IdempotencyReplayed` and `res.DryRun` for any call.

## Dry run

Operations whose documentation says "Supports WithDryRun" accept `clickambassador.WithDryRun()`: the API
validates and answers as the real call would, and changes nothing. On any other operation the client refuses
the call before sending it, so a dry run can never turn into a real run.

## Money safety

- Amounts are `int64` cents with a currency, in requests and responses.
- Operations that move money (`campaigns.fund`, `orders.pay`, `creator.payouts.request`, ...) say "moves
  money" in their documentation and have `MoneyMovement` set in `clickambassador.Operations()`. They need the
  `money:write` scope on top of their own and count against the token's optional daily spending cap
  (`me.Limits`); past the cap the API answers `forbidden`.
- Give an agent a token without `money:write`, or with a daily cap, and try money-moving calls with
  `WithDryRun()` first where supported.

## Versioning

This package follows semantic versioning; `clickambassador.Version` is the package version and
`clickambassador.APIVersion` the version of the API document it was generated from. Operation ids, paths and
field names in the API are permanent once shipped, so new API features arrive as minor versions here.

The typed surface (`*.gen.go`) is generated from the vendored document `openapi/openapi.json` by
`internal/gen` (`go generate ./...`); the hand-written transport, retries, errors and pagination live in the
other files and are never touched by regeneration. A daily workflow fetches the live document and opens a
pull request when it changed.

## Releases and provenance

Go needs no registry: a pushed `vX.Y.Z` tag is the release, served by `proxy.golang.org` and verified by the
Go checksum database. The release workflow also attaches a source archive to the GitHub release with a
build-provenance attestation:

```sh
gh release download v0.1.0 --repo clickambassador/clickambassador-go
gh attestation verify clickambassador-go-v0.1.0.tar.gz --repo clickambassador/clickambassador-go
```

Nothing is required from the repository owner to publish: no registry account and no secrets.

## Development

```sh
go test ./...                 # unit tests, every operation against a mock built from the OpenAPI document,
                              # and the public example against the live API (skipped when offline)
go generate ./...             # regenerate from openapi/openapi.json
go run ./internal/gen -fetch  # fetch the live document first
```

## Links

- Developer hub: <https://clickambassador.com/developers>
- API reference: <https://clickambassador.com/developers/api>
- OpenAPI document: <https://clickambassador.com/api/v1/openapi.json>
- For agents: <https://clickambassador.com/llms.txt>, hosted MCP server at `https://clickambassador.com/api/mcp`
- Security: [SECURITY.md](SECURITY.md) · Changes: [CHANGELOG.md](CHANGELOG.md) · License: [MIT](LICENSE)
