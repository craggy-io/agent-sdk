package openrouter

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
)

// Credits is what an OpenRouter account has bought and used, in US dollars.
type Credits struct {
	Total float64 `json:"total_credits"`
	Used  float64 `json:"total_usage"`
}

// Left is what remains to spend.
func (c Credits) Left() float64 { return c.Total - c.Used }

// Credits reads the account's credits (GET /credits).
func (c *Client) Credits(ctx context.Context) (Credits, error) {
	if err := c.checkBaseURL(); err != nil {
		return Credits{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL()+"/credits", nil)
	if err != nil {
		return Credits{}, err
	}
	hreq.Header.Set("Authorization", "Bearer "+c.APIKey)
	resp, err := c.httpClient().Do(hreq)
	if err != nil {
		return Credits{}, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Credits{}, MapHTTPError(resp.StatusCode, raw, resp.Header.Get("Retry-After"))
	}
	var out struct {
		Data Credits `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Credits{}, fmt.Errorf("openrouter: decode /credits: %w", err)
	}
	return out.Data, nil
}
