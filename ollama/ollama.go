// Package ollama is the Ollama Cloud provider: the models ollama.com runs,
// reached with an API key over its OpenAI-compatible Chat Completions API.
// That API streams as OpenRouter does, so the client is the openrouter one
// with each request rewritten into Ollama's dialect: no routing
// preferences or plugins, no tool_choice (it isn't taken), reasoning as
// reasoning_effort, usage asked for in the stream, and nothing it refuses
// (reasoning_details, cache_control).
//
// Model IDs are Ollama's own names with their tag (gpt-oss:120b), not
// OpenRouter's: Normalize drops an ollama/ prefix.
//
// Beside the model, Balance reads what is left of the account's credit
// (GET /api/balance) and List the models a key may use (GET /api/tags).
package ollama

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/craggy-io/agent-sdk/openrouter"
)

// DefaultBaseURL is Ollama Cloud's OpenAI-compatible root.
const DefaultBaseURL = "https://ollama.com/v1"

// DefaultAPIURL is Ollama Cloud's native API root.
const DefaultAPIURL = "https://ollama.com/api"

// New builds a client for an API key.
func New(apiKey string, opts ...openrouter.Option) *openrouter.Client {
	c := openrouter.New(apiKey, append([]openrouter.Option{openrouter.WithBaseURL(DefaultBaseURL)}, opts...)...)
	c.Rewrite = Rewrite
	return c
}

// Normalize turns a model ID into Ollama's.
func Normalize(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "ollama/")
}

// Rewrite turns an OpenRouter request body into Ollama's.
func Rewrite(body []byte) ([]byte, error) {
	var b map[string]any
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, err
	}
	for _, k := range []string{"provider", "plugins", "session_id", "models", "tool_choice", "parallel_tool_calls", "usage", "transforms"} {
		delete(b, k)
	}
	id, _ := b["model"].(string)
	b["model"] = Normalize(id)
	if r, ok := b["reasoning"].(map[string]any); ok {
		if effort, _ := r["effort"].(string); effort != "" {
			b["reasoning_effort"] = effort
		}
		delete(b, "reasoning")
	}
	if b["stream"] == true {
		b["stream_options"] = map[string]any{"include_usage": true}
	}
	if msgs, ok := b["messages"].([]any); ok {
		for _, m := range msgs {
			msg, ok := m.(map[string]any)
			if !ok {
				continue
			}
			delete(msg, "reasoning_details")
			if blocks, ok := msg["content"].([]any); ok {
				for _, blk := range blocks {
					if bm, ok := blk.(map[string]any); ok {
						delete(bm, "cache_control")
					}
				}
			}
		}
	}
	if tools, ok := b["tools"].([]any); ok {
		for _, t := range tools {
			if tm, ok := t.(map[string]any); ok {
				delete(tm, "cache_control")
			}
		}
	}
	return json.Marshal(b)
}

// Balance is what is left of an Ollama account's credit, in US dollars:
// the plan's allowance for the period and what was bought beside it.
type Balance struct {
	Included struct {
		BalanceUSD   float64 `json:"balance_usd"`
		AllowanceUSD float64 `json:"allowance_usd"`
		Period       struct {
			From  string `json:"from"`
			Until string `json:"until"`
		} `json:"period"`
	} `json:"included"`
	Purchased struct {
		BalanceUSD float64 `json:"balance_usd"`
	} `json:"purchased"`
	// Session and Weekly are a legacy plan's limits, in place of a
	// balance: how much of each is left, in percent.
	Session *Limit `json:"session,omitempty"`
	Weekly  *Limit `json:"weekly,omitempty"`
}

// Limit is a legacy plan's usage limit.
type Limit struct {
	RemainingPercent float64 `json:"remaining_percent"`
	ResetsAt         string  `json:"resets_at"`
}

// Left is what remains to spend: the period's allowance and what was bought.
func (b Balance) Left() float64 { return b.Included.BalanceUSD + b.Purchased.BalanceUSD }

// Total is what the period started with: the allowance and what was bought.
func (b Balance) Total() float64 { return b.Included.AllowanceUSD + b.Purchased.BalanceUSD }

// Option sets where Balance and List reach.
type Option func(*api)

type api struct {
	url    string
	client *http.Client
}

// WithAPIURL replaces the native API root.
func WithAPIURL(u string) Option { return func(a *api) { a.url = strings.TrimRight(u, "/") } }

// WithHTTPClient replaces the HTTP client.
func WithHTTPClient(c *http.Client) Option { return func(a *api) { a.client = c } }

func (a api) get(ctx context.Context, apiKey, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return openrouter.MapHTTPError(resp.StatusCode, raw, resp.Header.Get("Retry-After"))
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("ollama: decode %s: %w", path, err)
	}
	return nil
}

func apiOf(opts []Option) api {
	a := api{url: DefaultAPIURL, client: http.DefaultClient}
	for _, o := range opts {
		o(&a)
	}
	return a
}

// ReadBalance reads what is left of the account's credit (GET /api/balance).
func ReadBalance(ctx context.Context, apiKey string, opts ...Option) (Balance, error) {
	var b Balance
	err := apiOf(opts).get(ctx, apiKey, "/balance", &b)
	return b, err
}

// Listed is one model a key may use.
type Listed struct {
	ID     string
	Family string
	Size   string
}

// List reads the models a key may use (GET /api/tags), by the names a
// request takes.
func List(ctx context.Context, apiKey string, opts ...Option) ([]Listed, error) {
	var body struct {
		Models []struct {
			Name    string `json:"name"`
			Model   string `json:"model"`
			Details struct {
				Family        string `json:"family"`
				ParameterSize string `json:"parameter_size"`
			} `json:"details"`
		} `json:"models"`
	}
	if err := apiOf(opts).get(ctx, apiKey, "/tags", &body); err != nil {
		return nil, err
	}
	out := make([]Listed, 0, len(body.Models))
	for _, m := range body.Models {
		id := m.Model
		if id == "" {
			id = m.Name
		}
		out = append(out, Listed{ID: id, Family: m.Details.Family, Size: m.Details.ParameterSize})
	}
	return out, nil
}
