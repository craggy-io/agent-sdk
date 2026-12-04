package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/craggy-io/agent-sdk/openrouter"
)

// Spent is what the organization an admin key belongs to has spent since a
// time, in US dollars, from the Costs API (GET /organization/costs): every
// project and key, not only this client's. baseURL empty is OpenAI's.
func Spent(ctx context.Context, adminKey, baseURL string, since time.Time) (float64, error) {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	var total float64
	page := ""
	for range 100 {
		q := url.Values{"start_time": {strconv.FormatInt(since.Unix(), 10)}, "bucket_width": {"1d"}, "limit": {"180"}}
		if page != "" {
			q.Set("page", page)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/organization/costs?"+q.Encode(), nil)
		if err != nil {
			return 0, err
		}
		req.Header.Set("Authorization", "Bearer "+adminKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, err
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, openrouter.MapHTTPError(resp.StatusCode, raw, resp.Header.Get("Retry-After"))
		}
		var body struct {
			Data []struct {
				Results []struct {
					Amount struct {
						Value float64 `json:"value"`
					} `json:"amount"`
				} `json:"results"`
			} `json:"data"`
			HasMore  bool   `json:"has_more"`
			NextPage string `json:"next_page"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return 0, fmt.Errorf("openai: decode costs: %w", err)
		}
		for _, b := range body.Data {
			for _, r := range b.Results {
				total += r.Amount.Value
			}
		}
		if !body.HasMore || body.NextPage == "" {
			return total, nil
		}
		page = body.NextPage
	}
	return total, nil
}
