// Acting as a creator: a personal token (ca_cre_...) in CLICKAMBASSADOR_API_KEY.
//
//	CLICKAMBASSADOR_API_KEY=ca_cre_... go run ./examples/creator
//
// Reads only, plus one dry run: nothing is changed.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	clickambassador "github.com/clickambassador/clickambassador-go"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := clickambassador.NewClient() // token from CLICKAMBASSADOR_API_KEY

	me, err := client.Me.Get(ctx)
	if errors.Is(err, clickambassador.ErrUnauthorized) {
		log.Fatal("set CLICKAMBASSADOR_API_KEY to a personal creator token (Dashboard > Developers)")
	} else if err != nil {
		log.Fatal(err)
	}
	if me.Creator == nil {
		log.Fatal("this is an organization token; run ./examples/business")
	}
	fmt.Printf("@%s, scopes %v\n", me.Creator.Username, me.Scopes)

	balance, err := client.Creator.Balance.Get(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("available %d cents, pending %d cents (payouts from %d cents)\n", balance.AvailableCents, balance.PendingCents, balance.MinPayoutCents)

	// Campaigns open to this creator.
	found, err := client.Marketplace.Campaigns.Search(ctx, &clickambassador.MarketplaceCampaignsSearchParams{
		AvailableOnly: clickambassador.Ptr(true), Limit: 5,
	})
	if err != nil {
		log.Fatal(err)
	}
	for _, c := range found.Data {
		fmt.Printf("%-10s %s by %s: %s\n", c.Type, c.Name, c.OrgName, c.Headline.Label)
	}
	if len(found.Data) == 0 {
		return
	}

	// Would joining work? A dry run answers as the real call would and changes nothing.
	_, err = client.Creator.Campaigns.Join(ctx, found.Data[0].ID, nil, clickambassador.WithDryRun())
	var apiErr *clickambassador.Error
	switch {
	case errors.As(err, &apiErr):
		fmt.Printf("cannot join %s yet: %s\n", found.Data[0].Name, apiErr.Message)
	case err != nil:
		log.Fatal(err)
	default:
		fmt.Printf("can join %s\n", found.Data[0].Name)
	}
}
