package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/craggy-io/agent-sdk/model"
	"github.com/craggy-io/agent-sdk/openrouter"
)

func TestSampleSpeaksOpenAI(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range []string{
			`{"id":"c1","model":"gpt-5.1","choices":[{"index":0,"delta":{"content":"Hi"}}]}`,
			`{"id":"c1","model":"gpt-5.1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`,
			`{"id":"c1","model":"gpt-5.1","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens_details":{"reasoning_tokens":1}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", c)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	c := New("k", openrouter.WithBaseURL(srv.URL))
	resp, err := c.Sample(context.Background(), model.Request{
		Model: "openai/gpt-5.1", MaxOutputTokens: 100, Reasoning: model.ReasoningCfg{Effort: "low"},
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"},
			{Kind: model.KindAssistant, Text: "yo", Reasoning: &model.Reasoning{Details: json.RawMessage(`[{"type":"reasoning.text"}]`)}},
			{Kind: model.KindUser, Text: "again"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"provider", "plugins", "reasoning", "max_tokens"} {
		if _, ok := body[k]; ok {
			t.Errorf("body still has %s", k)
		}
	}
	if body["model"] != "gpt-5.1" || body["reasoning_effort"] != "low" || body["max_completion_tokens"] != float64(100) {
		t.Errorf("body %v", body)
	}
	if _, ok := body["messages"].([]any)[1].(map[string]any)["reasoning_details"]; ok {
		t.Error("reasoning_details sent to OpenAI")
	}
	if resp.Item.Text != "Hi" || resp.Usage.PromptTokens != 12 || resp.Usage.CachedTokens != 4 {
		t.Errorf("%+v", resp)
	}
}

func TestReasons(t *testing.T) {
	for id, want := range map[string]bool{"gpt-5.1": true, "o4-mini": true, "gpt-4o": false, "openai/gpt-4.1-mini": false} {
		if Reasons(id) != want {
			t.Errorf("Reasons(%q) != %v", id, want)
		}
	}
}

func TestRewriteSamplingParams(t *testing.T) {
	temp, topP, seed := 0.7, 0.9, 13
	// Non-reasoning model keeps temperature, top_p, and seed.
	raw, err := openrouter.BuildRequestBody(model.Request{
		Model: "openai/gpt-4o", Temperature: &temp, TopP: &topP, Seed: &seed,
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rewritten, err := Rewrite(raw)
	if err != nil {
		t.Fatal(err)
	}
	var b map[string]any
	if err := json.Unmarshal(rewritten, &b); err != nil {
		t.Fatal(err)
	}
	if b["temperature"] != 0.7 || b["top_p"] != 0.9 || b["seed"] != float64(13) {
		t.Fatalf("expected sampling params preserved on gpt-4o: %v", b)
	}

	// Reasoning model with reasoning_effort drops temperature/top_p but preserves seed.
	rawR, err := openrouter.BuildRequestBody(model.Request{
		Model: "openai/gpt-5.1", Reasoning: model.ReasoningCfg{Effort: "medium"},
		Temperature: &temp, TopP: &topP, Seed: &seed,
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rewrittenR, err := Rewrite(rawR)
	if err != nil {
		t.Fatal(err)
	}
	var br map[string]any
	if err := json.Unmarshal(rewrittenR, &br); err != nil {
		t.Fatal(err)
	}
	if _, ok := br["temperature"]; ok {
		t.Errorf("temperature should be stripped on reasoning model: %v", br)
	}
	if _, ok := br["top_p"]; ok {
		t.Errorf("top_p should be stripped on reasoning model: %v", br)
	}
	if br["seed"] != float64(13) {
		t.Errorf("seed should remain: %v", br)
	}
}

// TestLive asks the real API, when OPENAI_API_KEY is set.
func TestLive(t *testing.T) {
	key := os.Getenv("OPENAI_API_KEY")
	if key == "" || os.Getenv("AGENT_SDK_LIVE") == "" {
		t.Skip("set OPENAI_API_KEY and AGENT_SDK_LIVE=1")
	}
	resp, err := New(key).Sample(context.Background(), model.Request{Model: "gpt-5-mini", MaxOutputTokens: 400,
		Items: []model.Item{{Kind: model.KindUser, Text: "Say hi in one word."}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Item.Text == "" {
		t.Fatalf("%+v", resp)
	}
}
