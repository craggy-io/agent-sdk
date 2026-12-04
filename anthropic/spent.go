package anthropic

import (
	"context"
	"strconv"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// lookback is how far back the organization's cost analytics reach.
const lookback = 364 * 24 * time.Hour

// Spent is what the organization an Admin API key belongs to has spent
// since a time, in US dollars, from the Usage and Cost Analytics API: every
// request of every key, not only this client's. The analytics lag by some
// hours and reach back a year; an earlier since is read from a year ago.
func Spent(ctx context.Context, adminKey string, since time.Time, opts ...Option) (float64, error) {
	ro := []option.RequestOption{option.WithAPIKey(adminKey), option.WithMaxRetries(1)}
	for _, o := range opts {
		o(&ro)
	}
	client := sdk.NewClient(ro...)
	if floor := time.Now().Add(-lookback); since.Before(floor) {
		since = floor
	}
	pager := client.Beta.Organization.Analytics.Cost.ListAutoPaging(ctx,
		sdk.BetaOrganizationAnalyticsCostListParams{StartingAt: since.UTC(), Limit: sdk.Int(1000)})
	var cents float64
	for pager.Next() {
		amount, err := strconv.ParseFloat(pager.Current().Cost.Amount, 64)
		if err == nil {
			cents += amount
		}
	}
	if err := pager.Err(); err != nil {
		return 0, mapError(err)
	}
	return cents / 100, nil
}
