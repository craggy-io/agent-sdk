package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/craggy-io/agent-sdk/model"
	"github.com/craggy-io/agent-sdk/openrouter"
)

// Responses is a stateless Responses API provider. New continues to use Chat.
type Responses struct{ client *openrouter.Client }

func NewResponses(key string, opts ...openrouter.Option) *Responses {
	return &Responses{client: New(key, opts...)}
}

func (c *Responses) Model(ctx context.Context, id string) (model.ModelInfo, error) {
	return c.client.Model(ctx, Normalize(id))
}

func (c *Responses) Sample(ctx context.Context, r model.Request, emit func(model.Delta)) (model.Response, error) {
	body, err := responsesBody(r)
	if err != nil {
		return model.Response{}, &model.Error{Code: "invalid_request", Message: err.Error()}
	}
	resp, err := c.client.Stream(ctx, "/responses", body, r.IdleTimeout, func(ctx context.Context, _ context.CancelFunc, reader io.Reader, idle time.Duration) (model.Response, error) {
		return readResponses(ctx, reader, idle, emit, r.WebSearch != nil)
	})
	if e, ok := err.(*model.Error); ok && e.Raw != "" {
		var envelope struct{ Usage *responseUsage }
		if json.Unmarshal([]byte(e.Raw), &envelope) == nil && envelope.Usage != nil {
			u := envelope.Usage.modelUsage()
			e.Usage = &u
		}
		e.Raw = ""
	}
	return resp, err
}

type object = map[string]any

// Keep only ciphertext, never summaries or plaintext reasoning. Position is
// relative to function calls so interleaved reasoning survives parallel calls.
type continuity struct {
	Before int    `json:"before"`
	Cipher string `json:"encrypted_content"`
}

func responsesBody(r model.Request) ([]byte, error) {
	if r.Seed != nil {
		return nil, fmt.Errorf("Responses does not support seed")
	}
	if r.Reasoning.Enabled != nil || r.Reasoning.MaxTokens != 0 {
		return nil, fmt.Errorf("Responses requires reasoning.effort instead of enabled or max_tokens")
	}
	if len(r.Fallbacks) > 0 || r.Provider != (model.ProviderPrefs{}) {
		return nil, fmt.Errorf("Responses does not support routing preferences or fallbacks")
	}
	if r.Cache != "" && r.Cache != "auto" {
		return nil, fmt.Errorf("unsupported Responses cache policy %q", r.Cache)
	}
	input := []object{}
	for _, it := range r.Items {
		switch it.Kind {
		case model.KindSystem:
			input = append(input, object{"role": "system", "content": it.Text})
		case model.KindUser, model.KindNotice, model.KindSummary:
			input = append(input, object{"role": "user", "content": it.Text})
		case model.KindToolResult:
			input = append(input, object{"type": "function_call_output", "call_id": it.CallID, "output": it.Text})
		case model.KindAssistant:
			var opaque []continuity
			if it.Reasoning != nil && len(it.Reasoning.Details) > 0 {
				if err := json.Unmarshal(it.Reasoning.Details, &opaque); err != nil {
					return nil, fmt.Errorf("invalid Responses continuity")
				}
			}
			for i := 0; i <= len(it.Calls); i++ {
				for len(opaque) > 0 && opaque[0].Before == i {
					if opaque[0].Cipher == "" {
						return nil, fmt.Errorf("missing encrypted reasoning")
					}
					input = append(input, object{"type": "reasoning", "summary": []string{}, "encrypted_content": opaque[0].Cipher})
					opaque = opaque[1:]
				}
				if i == 0 && it.Text != "" {
					input = append(input, object{"role": "assistant", "content": it.Text})
				}
				if i < len(it.Calls) {
					call := it.Calls[i]
					input = append(input, object{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": string(call.Args)})
				}
			}
			if len(opaque) > 0 {
				return nil, fmt.Errorf("invalid reasoning position")
			}
		default:
			return nil, fmt.Errorf("unsupported item kind %q", it.Kind)
		}
	}
	b := object{"model": Normalize(r.Model), "input": input, "stream": true, "store": false, "include": []string{"reasoning.encrypted_content"}}
	if r.Reasoning.Effort != "" {
		b["reasoning"] = object{"effort": r.Reasoning.Effort}
	}
	if r.MaxOutputTokens != 0 {
		b["max_output_tokens"] = r.MaxOutputTokens
	}
	if r.Temperature != nil {
		b["temperature"] = *r.Temperature
	}
	if r.TopP != nil {
		b["top_p"] = *r.TopP
	}
	if web := r.WebSearch; web != nil {
		if len(r.Tools) > 0 || r.ParallelToolCalls || (r.ToolChoice != "" && r.ToolChoice != "required") {
			return nil, fmt.Errorf("web search requires a dedicated request without function tools or other tool choices")
		}
		tool := object{"type": "web_search"}
		if len(web.AllowedDomains) > 100 {
			return nil, fmt.Errorf("web search supports at most 100 allowed domains")
		}
		if len(web.AllowedDomains) > 0 {
			for _, domain := range web.AllowedDomains {
				if domain == "" || strings.ContainsAny(domain, "/?#:@ \t\r\n") {
					return nil, fmt.Errorf("web search filters require bare domain names")
				}
			}
			tool["filters"] = object{"allowed_domains": web.AllowedDomains}
		}
		b["tools"] = []object{tool}
		b["tool_choice"] = "required"
		b["max_tool_calls"] = 1
		b["include"] = []string{"reasoning.encrypted_content", "web_search_call.action.sources"}
	} else if len(r.Tools) > 0 {
		tools := make([]object, 0, len(r.Tools))
		for _, t := range r.Tools {
			schema := t.Schema
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, object{"type": "function", "name": t.Name, "description": t.Description, "parameters": schema, "strict": false})
		}
		b["tools"] = tools
		b["parallel_tool_calls"] = r.ParallelToolCalls
	}
	switch r.ToolChoice {
	case "":
	case "auto", "none", "required":
		b["tool_choice"] = r.ToolChoice
	default:
		b["tool_choice"] = object{"type": "function", "name": r.ToolChoice}
	}
	return json.Marshal(b)
}

type responseUsage struct {
	Input        *int `json:"input_tokens"`
	Output       *int `json:"output_tokens"`
	InputDetails struct {
		Cached *int `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputDetails struct {
		Reasoning *int `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

func (u responseUsage) modelUsage() model.Usage {
	var v model.Usage
	set := func(name string, dst, src *int) {
		if src != nil {
			*dst = *src
			v.Reported = append(v.Reported, name)
		}
	}
	set(model.UsagePromptTokens, &v.PromptTokens, u.Input)
	set(model.UsageCachedTokens, &v.CachedTokens, u.InputDetails.Cached)
	set(model.UsageCompletionTokens, &v.CompletionTokens, u.Output)
	set(model.UsageReasoningTokens, &v.ReasoningTokens, u.OutputDetails.Reasoning)
	return v
}

type responseError struct{ Code, Message string }
type outputItem struct {
	Type, Status, Name, Arguments string
	CallID                        string `json:"call_id"`
	Cipher                        string `json:"encrypted_content"`
	Action                        struct {
		Sources []model.WebSource
	}
	Content []struct {
		Type, Text, Refusal string
		Annotations         []struct {
			Type string
			model.WebCitation
		}
	}
}
type responseEvent struct {
	Type, Delta string
	responseError
	Error       *responseError
	OutputIndex int `json:"output_index"`
	Item        outputItem
	Response    struct {
		ID, Model, Status string
		Output            []outputItem
		Error             *responseError
		Usage             *responseUsage
		Incomplete        struct{ Reason string } `json:"incomplete_details"`
	}
}

func (e responseEvent) finish(search bool) (model.Response, error) {
	r := e.Response
	out := model.Response{GenerationID: r.ID, ServedModel: r.Model, Provider: "openai", Item: model.Item{Kind: model.KindAssistant, ServedBy: r.Model, Finish: model.FinishStop}}
	if r.Usage != nil {
		out.Usage = r.Usage.modelUsage()
	}
	// Count terminal items once, even when the provider returns incomplete
	// output or an error. A single tool call can contain several queries.
	for _, it := range r.Output {
		if it.Type == "web_search_call" {
			out.Usage.WebSearchCalls++
		}
	}
	if out.Usage.WebSearchCalls > 0 {
		out.Usage.Reported = append(out.Usage.Reported, model.UsageWebSearchCalls)
	}
	fail := func(code, msg string) (model.Response, error) {
		if code == "" {
			code = "provider_error"
		}
		if msg == "" {
			msg = "Responses provider returned an error without a message"
		}
		err := &model.Error{Code: code, Message: msg, ContextExceeded: code == "context_length_exceeded", Transient: code == "server_error" || code == "rate_limit_exceeded"}
		if r.Usage != nil || out.Usage.WebSearchCalls > 0 {
			err.Usage = &out.Usage
		}
		return model.Response{}, err
	}
	if r.Error != nil {
		return fail(r.Error.Code, r.Error.Message)
	}
	if e.Type == "error" {
		if e.Error != nil {
			return fail(e.Error.Code, e.Error.Message)
		}
		return fail(e.Code, e.Message)
	}
	if e.Type == "response.incomplete" && r.Status == "incomplete" {
		switch r.Incomplete.Reason {
		case "max_output_tokens":
			out.Item.Finish = model.FinishLength
		case "content_filter":
			out.Item.Finish = model.FinishContentFilter
		default:
			return fail("incomplete", "incomplete Responses sample")
		}
		return out, nil
	}
	if e.Type != "response.completed" || r.Status != "completed" {
		return fail("response_failed", "Responses sample did not complete")
	}
	if out.Usage.WebSearchCalls > 1 || (!search && out.Usage.WebSearchCalls != 0) {
		return fail("unexpected_web_search", "unexpected Responses web search count")
	}
	var opaque []continuity
	seen := map[string]bool{}
	for _, it := range r.Output {
		if it.Status != "" && it.Status != "completed" {
			return fail("incomplete_item", "unfinished output item")
		}
		switch it.Type {
		case "web_search_call":
			if it.Status != "completed" {
				return fail("incomplete_item", "web search did not complete")
			}
			for _, source := range it.Action.Sources {
				if source.URL != "" {
					out.WebSources = append(out.WebSources, source)
				}
			}
		case "reasoning":
			if it.Cipher != "" {
				opaque = append(opaque, continuity{len(out.Item.Calls), it.Cipher})
			}
		case "message":
			for _, p := range it.Content {
				switch p.Type {
				case "output_text":
					if len(p.Annotations) > 0 {
						offset := utf8.RuneCountInString(out.Item.Text)
						for _, a := range p.Annotations {
							if a.Type == "url_citation" && a.URL != "" {
								a.StartIndex += offset
								a.EndIndex += offset
								out.WebCitations = append(out.WebCitations, a.WebCitation)
							}
						}
					}
					out.Item.Text += p.Text
				case "refusal":
					out.Item.Text += p.Refusal
					out.Item.Finish = model.FinishContentFilter
				default:
					return fail("unsupported_content", "unexpected Responses message content")
				}
			}
		case "function_call":
			if search {
				return fail("unexpected_function", "unexpected function call in web search")
			}
			if it.CallID == "" || it.Name == "" || seen[it.CallID] {
				return fail("bad_call", "missing or duplicate function call identity")
			}
			seen[it.CallID] = true
			args := json.RawMessage(it.Arguments)
			if len(args) == 0 {
				return fail("bad_call", "missing function arguments")
			}
			out.Item.Calls = append(out.Item.Calls, model.ToolCall{ID: it.CallID, Name: it.Name, Args: args, ArgsOK: json.Valid(args)})
		default:
			return fail("unsupported_output", "unexpected Responses output item")
		}
	}
	if out.Item.Finish == model.FinishContentFilter {
		out.Item.Calls = nil
		return out, nil
	}
	if search && out.Usage.WebSearchCalls == 0 {
		return fail("missing_web_search", "Responses returned an answer without the required web search")
	}
	if len(out.Item.Calls) > 0 {
		out.Item.Finish = model.FinishToolCalls
	} else if strings.TrimSpace(out.Item.Text) == "" {
		return fail("empty_response", "empty Responses sample")
	}
	if len(opaque) > 0 {
		details, _ := json.Marshal(opaque)
		out.Item.Reasoning = &model.Reasoning{Details: details}
	}
	return out, nil
}

// Stream deltas for display only. Only the terminal snapshot can authorize calls.
func readResponses(ctx context.Context, body io.Reader, idle time.Duration, emit func(model.Delta), search bool) (model.Response, error) {
	lines := openrouter.StreamLines(ctx, io.LimitReader(body, 128<<20))
	timer := time.NewTimer(idle)
	defer timer.Stop()
	indexes := map[int]int{}
	for {
		select {
		case <-ctx.Done():
			return model.Response{}, ctx.Err()
		case <-timer.C:
			return model.Response{}, &model.Error{Code: "idle_timeout", Message: "Responses stream idle", Transient: true}
		case line := <-lines:
			if ctx.Err() != nil {
				return model.Response{}, ctx.Err()
			}
			if line.Err != nil {
				return model.Response{}, &model.Error{Code: "unfinished_stream", Message: "Responses stream ended before completion", Transient: true}
			}
			timer.Reset(idle)
			data, ok := strings.CutPrefix(line.Text, "data:")
			if !ok {
				continue
			}
			var e responseEvent
			if json.Unmarshal([]byte(data), &e) != nil {
				return model.Response{}, &model.Error{Code: "bad_chunk", Message: "invalid Responses event"}
			}
			switch e.Type {
			case "response.output_item.added":
				if e.Item.Type == "function_call" {
					indexes[e.OutputIndex] = len(indexes)
				}
			case "response.output_text.delta":
				if emit != nil {
					emit(model.Delta{Kind: "text", Text: e.Delta})
				}
			case "response.function_call_arguments.delta":
				if i, ok := indexes[e.OutputIndex]; ok && emit != nil {
					emit(model.Delta{Kind: "tool_args", CallIndex: i, Text: e.Delta})
				}
			case "response.completed", "response.incomplete", "response.failed", "response.cancelled", "error":
				return e.finish(search)
			}
		}
	}
}
