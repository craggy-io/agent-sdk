package openrouter

import (
	"encoding/json"
	"testing"

	"github.com/craggy-io/agent-sdk/model"
)

func TestBuildRequestBodySamplingParams(t *testing.T) {
	temp := 0.75
	topP := 0.9
	seed := 42
	raw, err := BuildRequestBody(model.Request{
		Model:       "openai/gpt-4o",
		Items:       []model.Item{{Kind: model.KindUser, Text: "hi"}},
		Temperature: &temp,
		TopP:        &topP,
		Seed:        &seed,
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["temperature"] != 0.75 || got["top_p"] != 0.9 || got["seed"] != float64(42) {
		t.Fatalf("sampling params missing or wrong: %v", got)
	}

	// Nil sampling params must be omitted so require_parameters routes cleanly.
	rawOmit, err := BuildRequestBody(model.Request{
		Model: "openai/gpt-4o",
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var gotOmit map[string]any
	if err := json.Unmarshal(rawOmit, &gotOmit); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"temperature", "top_p", "seed"} {
		if _, ok := gotOmit[k]; ok {
			t.Errorf("expected %s to be omitted when nil", k)
		}
	}
}
