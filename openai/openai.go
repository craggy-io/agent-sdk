// Package openai is the OpenAI provider: it implements model.Provider over
// OpenAI's Responses (NewResponses) and Chat Completions (New) APIs.
// Chat Completions streams as OpenRouter does, so
// the client is the openrouter one with each request rewritten into
// OpenAI's dialect: no routing preferences or plugins, reasoning as
// reasoning_effort, max_completion_tokens, usage asked for in the stream,
// and nothing OpenAI refuses (reasoning_details, cache_control).
//
// Model IDs are OpenAI's own (gpt-5.1), not OpenRouter's (openai/gpt-5.1):
// Normalize drops the prefix.
package openai

import (
	"encoding/json"
	"strings"

	"github.com/craggy-io/agent-sdk/openrouter"
)

// DefaultBaseURL is the OpenAI API root.
const DefaultBaseURL = "https://api.openai.com/v1"

// New builds a client for an API key.
func New(apiKey string, opts ...openrouter.Option) *openrouter.Client {
	c := openrouter.New(apiKey, append([]openrouter.Option{openrouter.WithBaseURL(DefaultBaseURL)}, opts...)...)
	c.Rewrite = Rewrite
	return c
}

// Normalize turns a model ID into OpenAI's.
func Normalize(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "openai/")
}

// Reasons is whether a model takes reasoning_effort: the o-series and
// GPT-5 on, not GPT-4 and its chat models.
func Reasons(id string) bool {
	id = Normalize(id)
	if strings.HasPrefix(id, "gpt-4") || strings.HasPrefix(id, "gpt-3") || strings.HasPrefix(id, "chatgpt-") {
		return false
	}
	return strings.HasPrefix(id, "o") || strings.HasPrefix(id, "gpt-")
}

// Rewrite turns an OpenRouter request body into OpenAI's.
func Rewrite(body []byte) ([]byte, error) {
	var b map[string]any
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, err
	}
	for _, k := range []string{"provider", "plugins", "session_id", "models"} {
		delete(b, k)
	}
	id, _ := b["model"].(string)
	b["model"] = Normalize(id)
	if r, ok := b["reasoning"].(map[string]any); ok {
		if effort, _ := r["effort"].(string); effort != "" && Reasons(id) {
			b["reasoning_effort"] = effort
		}
		delete(b, "reasoning")
	}
	// OpenAI reasoning models (o-series and GPT-5 when reasoning_effort is set)
	// reject custom temperature and top_p parameters.
	if _, hasEffort := b["reasoning_effort"]; hasEffort && Reasons(id) {
		delete(b, "temperature")
		delete(b, "top_p")
	}
	if n, ok := b["max_tokens"]; ok {
		b["max_completion_tokens"] = n
		delete(b, "max_tokens")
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
