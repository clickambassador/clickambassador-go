package main

import (
	"context"
	"errors"
	"testing"
	"time"

	clickambassador "github.com/clickambassador/clickambassador-go"
)

// Runs the example against the live API. Skipped when the API cannot be reached.
func TestPublicExampleAgainstTheLiveAPI(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := clickambassador.NewClient(clickambassador.WithAPIKey(""), clickambassador.WithBaseURL("https://clickambassador.com"))

	err := run(ctx, client)
	if clickambassador.IsNetwork(err) || errors.Is(err, context.DeadlineExceeded) {
		t.Skipf("offline: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}

	// Without a token everything else answers a typed 401.
	_, err = client.Me.Get(ctx)
	var apiErr *clickambassador.Error
	if !errors.As(err, &apiErr) || !errors.Is(err, clickambassador.ErrUnauthorized) || apiErr.StatusCode != 401 || apiErr.Message == "" {
		t.Errorf("want a typed unauthorized error, got %v", err)
	}
}
