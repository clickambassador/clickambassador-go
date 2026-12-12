// Public marketplace reads: no token needed.
//
//	go run ./examples/public
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	clickambassador "github.com/clickambassador/clickambassador-go"
)

func run(ctx context.Context, client *clickambassador.Client) error {
	// One page, with its pagination.
	page, err := client.Public.Campaigns.List(ctx, &clickambassador.PublicCampaignsListParams{Sort: "newest"})
	if err != nil {
		return err
	}
	fmt.Printf("%d open campaigns on page %d (more: %t)\n", len(page.Data), page.Pagination.Page, page.Pagination.HasMore)

	// Every page, lazily.
	creators := client.Public.Creators.ListAll(ctx, nil)
	for n := 0; n < 5 && creators.Next(); n++ {
		c := creators.Value()
		fmt.Printf("creator @%s (%s)\n", c.Username, c.DisplayName)
	}
	if err := creators.Err(); err != nil {
		return err
	}

	categories, err := client.Public.Categories.List(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("%d creator categories\n", len(categories))

	// The machine index of everything the API can do, also without a token.
	ops, err := client.Operations.List(ctx, nil)
	if err != nil {
		return err
	}
	fmt.Printf("%d operations in the live API, %d in this SDK (API document %s)\n", len(ops), len(clickambassador.Operations()), clickambassador.APIVersion)
	return nil
}

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := run(ctx, clickambassador.NewClient(clickambassador.WithAPIKey(""))); err != nil {
		log.Fatal(err)
	}
}
