package ollama

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/craggy-io/agent-sdk/model"
	"github.com/craggy-io/agent-sdk/openrouter"
)

func TestSampleSpeaksOllama(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth %q", r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range []string{
			`{"id":"c1","model":"gpt-oss:120b","choices":[{"index":0,"delta":{"content":"Hi"}}]}`,
			`{"id":"c1","model":"gpt-oss:120b","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"id":"c1","model":"gpt-oss:120b","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", c)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	c := New("k", openrouter.WithBaseURL(srv.URL))
	resp, err := c.Sample(context.Background(), model.Request{
		Model: "ollama/gpt-oss:120b", MaxOutputTokens: 100, Reasoning: model.ReasoningCfg{Effort: "low"},
		ToolChoice: "required",
		Items:      []model.Item{{Kind: model.KindUser, Text: "hi"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"provider", "plugins", "reasoning", "tool_choice"} {
		if _, ok := body[k]; ok {
			t.Errorf("body still has %s", k)
		}
	}
	if body["model"] != "gpt-oss:120b" || body["reasoning_effort"] != "low" || body["max_tokens"] != float64(100) {
		t.Errorf("body %v", body)
	}
	if resp.Item.Text != "Hi" || resp.Usage.PromptTokens != 12 {
		t.Errorf("%+v", resp)
	}
}

func TestBalanceAndList(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/balance":
			fmt.Fprint(w, `{"included":{"balance_usd":42.5,"allowance_usd":60,"period":{"from":"2026-12-01T00:00:00Z","until":"2027-01-01T00:00:00Z"}},"purchased":{"balance_usd":10}}`)
		case "/tags":
			fmt.Fprint(w, `{"models":[{"name":"gpt-oss:120b","model":"gpt-oss:120b","details":{"family":"gptoss","parameter_size":"116.8B"}}]}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ctx := context.Background()
	b, err := ReadBalance(ctx, "k", WithAPIURL(srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if b.Left() != 52.5 || b.Total() != 70 || b.Included.Period.Until == "" {
		t.Errorf("balance %+v", b)
	}
	list, err := List(ctx, "k", WithAPIURL(srv.URL))
	if err != nil || len(list) != 1 || list[0].ID != "gpt-oss:120b" {
		t.Errorf("list %v %v", list, err)
	}
}

// TestLive calls Ollama Cloud: it needs OLLAMA_API_KEY and AGENT_SDK_LIVE=1.
func TestLive(t *testing.T) {
	key := os.Getenv("OLLAMA_API_KEY")
	if key == "" || os.Getenv("AGENT_SDK_LIVE") != "1" {
		t.Skip("needs OLLAMA_API_KEY and AGENT_SDK_LIVE=1")
	}
	ctx := context.Background()
	if _, err := ReadBalance(ctx, key); err != nil {
		t.Fatal(err)
	}
	resp, err := New(key).Sample(ctx, model.Request{Model: "gpt-oss:20b", MaxOutputTokens: 200,
		Items: []model.Item{{Kind: model.KindUser, Text: "Say hi in one word."}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Item.Text == "" || resp.Usage.PromptTokens == 0 {
		t.Errorf("%+v", resp)
	}
}

func TestPriceOf(t *testing.T) {
	peak := time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC) // a Wednesday
	if p, ok := PriceOf("ollama/gpt-oss:120b", peak); !ok || p.In != 0.15 {
		t.Errorf("gpt-oss %v %v", p, ok)
	}
	if p, ok := PriceOf("deepseek-v4-pro:0813", peak); !ok || p.In != 1.32 {
		t.Errorf("tagged %v %v", p, ok)
	}
	if p, _ := PriceOf("deepseek-v4-pro", peak.Add(6*time.Hour)); p.In != 0.66 {
		t.Errorf("off-peak %v", p)
	}
	if c, ok := Cost("kimi-k3", peak, 1_000_000, 500_000, 100_000); !ok || c < 1.5+0.15+1.5-1e-9 || c > 3.15+1e-9 {
		t.Errorf("cost %v", c)
	}
	if _, ok := PriceOf("nope", peak); ok {
		t.Error("unknown priced")
	}
}
