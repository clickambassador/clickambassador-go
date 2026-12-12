// Acting as a business: an organization token (ca_org_...) in CLICKAMBASSADOR_API_KEY.
//
//	CLICKAMBASSADOR_API_KEY=ca_org_... go run ./examples/business
//
// Reads only, plus one dry run: nothing is changed and no money moves.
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
		log.Fatal("set CLICKAMBASSADOR_API_KEY to an organization token (Dashboard > Developers)")
	} else if err != nil {
		log.Fatal(err)
	}
	if me.Organization == nil {
		log.Fatal("this is a creator token; run ./examples/creator")
	}
	fmt.Printf("%s in %s (%s), scopes %v\n", me.User.Email, me.Organization.Name, me.Organization.Role, me.Scopes)

	// Every campaign, page by page. Money is integer cents.
	var first *clickambassador.CampaignSummary
	campaigns := client.Campaigns.ListAll(ctx, &clickambassador.CampaignsListParams{Limit: 50})
	for campaigns.Next() {
		c := campaigns.Value()
		if first == nil {
			first = &c
		}
		fmt.Printf("%-12s %-10s %s  budget %d.%02d %s\n", c.Type, c.Status, c.Name, c.BudgetCents/100, c.BudgetCents%100, c.Currency)
	}
	if err := campaigns.Err(); err != nil {
		log.Fatal(err)
	}
	if first == nil {
		return
	}

	// A dry run of a money-moving call: checks the amount, the permission and the campaign, starts nothing.
	var res clickambassador.Response
	funding, err := client.Campaigns.Fund(ctx, first.ID, &clickambassador.CampaignsFundParams{AmountCents: 50_00},
		clickambassador.WithDryRun(), clickambassador.WithResponse(&res))
	var apiErr *clickambassador.Error
	switch {
	case errors.As(err, &apiErr):
		fmt.Printf("funding would be refused: %s (%s)\n", apiErr.Message, apiErr.Code)
	case err != nil:
		log.Fatal(err)
	default:
		fmt.Printf("funding %d cents %s would be accepted (dry run: %t)\n", funding.AmountCents, funding.Currency, res.DryRun)
	}
}
