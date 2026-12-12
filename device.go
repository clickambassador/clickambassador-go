package clickambassador

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"
)

// DeviceLoginParams asks for a token on behalf of a person who will approve it in a browser.
type DeviceLoginParams struct {
	ClientName string   // shown to the person approving, for example "acme-cli"
	Audience   string   // "business" (organization token) or "creator" (personal token)
	Scopes     []string // for example []string{"campaigns:read"}; "*" is everything
}

// DeviceCode is the answer to StartDeviceLogin (RFC 8628). Show the person UserCode and
// VerificationURI (or just VerificationURIComplete), then call WaitForDeviceToken.
type DeviceCode struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"` // seconds
	Interval                int    `json:"interval"`   // seconds between polls
}

// DeviceToken is the token a person approved. AccessToken is shown once: store it safely.
type DeviceToken struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	Scope       string `json:"scope"`      // space separated
	ExpiresIn   int    `json:"expires_in"` // seconds; 0 when the token does not expire
	Audience    string `json:"audience"`
}

// StartDeviceLogin begins a device login. It needs no token.
func (c *Client) StartDeviceLogin(ctx context.Context, params DeviceLoginParams) (*DeviceCode, error) {
	var out DeviceCode
	err := c.t.oauth(ctx, "/api/v1/auth/device/code", map[string]any{
		"client_name": params.ClientName, "audience": params.Audience, "scopes": orEmpty(params.Scopes),
	}, &out)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// WaitForDeviceToken polls until the person approves or denies the request, the code expires, or ctx
// ends. A denial is an *Error with Code "access_denied"; an expiry is "expired_token".
func (c *Client) WaitForDeviceToken(ctx context.Context, code *DeviceCode) (*DeviceToken, error) {
	interval := time.Duration(code.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	for {
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		var out DeviceToken
		err := c.t.oauth(ctx, "/api/v1/auth/device/token", map[string]any{
			"grant_type": "urn:ietf:params:oauth:grant-type:device_code", "device_code": code.DeviceCode,
		}, &out)
		apiErr, _ := err.(*Error)
		switch {
		case err == nil:
			return &out, nil
		case apiErr != nil && apiErr.Code == "authorization_pending":
		case apiErr != nil && apiErr.Code == "slow_down":
			interval += 5 * time.Second
		default:
			return nil, err
		}
	}
}

// oauth posts to a device-login endpoint. These speak OAuth's wire format ({error, error_description}),
// not the API envelope; the OAuth error becomes the Error's Code.
func (t *transport) oauth(ctx context.Context, path string, body map[string]any, out any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.baseURL+path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", t.userAgent)
	res, err := t.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode < 300 {
		return json.Unmarshal(raw, out)
	}
	var oauthErr struct {
		Error       ErrorCode `json:"error"`
		Description string    `json:"error_description"`
	}
	if json.Unmarshal(raw, &oauthErr) != nil || oauthErr.Error == "" {
		return parseError(res, raw)
	}
	return &Error{StatusCode: res.StatusCode, Code: oauthErr.Error, Message: oauthErr.Description, RequestID: requestID(res.Header), RetryAfter: retryAfter(res.Header)}
}
