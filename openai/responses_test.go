package openai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/craggy-io/agent-sdk/model"
	"github.com/craggy-io/agent-sdk/openrouter"
)

func TestResponsesRoundTrip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/responses" || r.Header.Get("Authorization") != "Bearer test" {
			t.Error("wrong route or auth")
		}
		var b object
		if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
			t.Error(err)
			return
		}
		input := b["input"].([]any)
		if len(input) > 1 {
			raw, _ := json.Marshal(input)
			for _, part := range []string{"opaque", "function_call_output", "call_a", "call_b", "result"} {
				if !strings.Contains(string(raw), part) {
					t.Errorf("missing %s in %s", part, raw)
				}
			}
			fmt.Fprintln(w, `data: {"type":"response.output_text.delta","delta":"done"}`)
			fmt.Fprintln(w, `data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}}`)
			return
		}
		if b["model"] != "example" || b["store"] != false || b["parallel_tool_calls"] != true || b["reasoning"].(object)["effort"] != "low" || b["tool_choice"].(object)["name"] != "count" || b["tools"].([]any)[0].(object)["name"] != "count" || b["max_output_tokens"] != float64(300) {
			t.Errorf("bad request %v", b)
		}
		fmt.Fprintln(w, `data: {"type":"response.reasoning_text.delta","delta":"PRIVATE"}`)
		for i := 1; i <= 2; i++ {
			fmt.Fprintf(w, "data: {\"type\":\"response.output_item.added\",\"output_index\":%d,\"item\":{\"type\":\"function_call\"}}\n\n", i)
			fmt.Fprintf(w, "data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":%d,\"delta\":\"{}\"}\n\n", i)
		}
		fmt.Fprintln(w, `data: {"type":"response.completed","response":{"id":"resp","model":"snapshot","status":"completed","output":[{"type":"reasoning","encrypted_content":"opaque","summary":[{"text":"PRIVATE"}]},{"type":"function_call","id":"fc1","name":"count","call_id":"call_a","arguments":"{}"},{"type":"function_call","name":"count","call_id":"call_b","arguments":"{}"}],"usage":{"input_tokens":10,"input_tokens_details":{"cached_tokens":0},"output_tokens":6,"output_tokens_details":{"reasoning_tokens":4}}}}`)
	}))
	defer srv.Close()
	p := NewResponses("test", openrouter.WithBaseURL(srv.URL))
	req := model.Request{Model: "openai/example", Items: []model.Item{{Kind: model.KindUser, Text: "count"}}, Tools: []model.Tool{{Name: "count"}}, ParallelToolCalls: true, Reasoning: model.ReasoningCfg{Effort: "low"}, ToolChoice: "count", MaxOutputTokens: 300}
	var deltas []model.Delta
	emit := func(d model.Delta) { deltas = append(deltas, d) }
	got, err := p.Sample(t.Context(), req, emit)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "PRIVATE") || got.ServedModel != "snapshot" || got.GenerationID != "resp" || got.Item.Finish != model.FinishToolCalls || len(got.Item.Calls) != 2 || got.Item.Calls[0].ID != "call_a" || !got.Item.Calls[1].ArgsOK || len(deltas) != 2 || deltas[1].CallIndex != 1 || got.Usage.PromptTokens != 10 || got.Usage.CompletionTokens != 6 || got.Usage.ReasoningTokens != 4 || len(got.Usage.Reported) != 4 {
		t.Fatalf("%s %v", raw, deltas)
	}
	req.Items = append(req.Items, got.Item)
	for _, call := range got.Item.Calls {
		req.Items = append(req.Items, model.Item{Kind: model.KindToolResult, CallID: call.ID, Text: "result"})
	}
	got, err = p.Sample(t.Context(), req, emit)
	if err != nil || got.Item.Text != "done" || len(deltas) != 3 || deltas[2].Text != "done" {
		t.Fatalf("%+v %v %v", got, err, deltas)
	}
}

func TestResponsesTerminalStates(t *testing.T) {
	for _, tc := range []struct {
		event, code string
		finish      model.Finish
	}{
		{`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[{"type":"function_call","arguments":"{}"}]}}`, "", model.FinishLength},
		{`{"type":"response.failed","response":{"error":{"code":"context_length_exceeded"},"usage":{"input_tokens":22}}}`, "context_length_exceeded", ""},
		{`{"type":"error","code":"server_error"}`, "server_error", ""},
		{`{"type":"response.output_text.delta","delta":"unfinished"}`, "unfinished_stream", ""},
		{`{"type":"response.completed","response":{"status":"completed","output":[]}}`, "empty_response", ""},
		{"{", "bad_chunk", ""},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		got, err := readResponses(ctx, strings.NewReader("data: "+tc.event), time.Second, nil)
		cancel()
		var e *model.Error
		if len(got.Item.Calls) > 0 || got.Item.Finish != tc.finish || (tc.code == "" && err != nil) || (tc.code != "" && (!errors.As(err, &e) || e.Code != tc.code)) {
			t.Fatalf("%s: %+v %v", tc.event, got, err)
		}
		if tc.code == "context_length_exceeded" && (!e.ContextExceeded || e.Usage.PromptTokens != 22) {
			t.Fatal(e)
		}
	}
}

func TestResponsesRejectsUnsupportedAndCancels(t *testing.T) {
	for _, req := range []model.Request{{Seed: new(int)}, {Reasoning: model.ReasoningCfg{MaxTokens: 10}}, {Fallbacks: []string{"other"}}, {Cache: "manual"}} {
		if _, err := responsesBody(req); err == nil {
			t.Errorf("accepted %+v", req)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/err/responses" {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(429)
			fmt.Fprint(w, `{"error":{"message":"busy"},"usage":{"input_tokens":3}}`)
			return
		}
		fmt.Fprintln(w, `data: {"type":"response.output_text.delta","delta":"x"}`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	sample := func(url string, fn func(model.Delta)) error {
		_, err := NewResponses("test", openrouter.WithBaseURL(url)).Sample(ctx, model.Request{IdleTimeout: time.Second}, fn)
		return err
	}
	var e *model.Error
	if err := sample(srv.URL+"/err", nil); !errors.As(err, &e) || e.Status != 429 || e.RetryAfter != 2*time.Second || e.Usage.PromptTokens != 3 || e.Raw != "" {
		t.Fatal(err)
	}
	if err := sample(srv.URL, nil); !errors.As(err, &e) || e.Code != "idle_timeout" {
		t.Fatal(err)
	}
	if err := sample(srv.URL, func(model.Delta) { cancel() }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestResponsesStreamErrors(t *testing.T) {
	for _, tc := range []struct {
		name, event, code, message string
		transient                  bool
	}{
		{"nested", `{"type":"error","error":{"code":"invalid_function_parameters","message":"Invalid schema for tool","encrypted_content":"PRIVATE"}}`, "invalid_function_parameters", "Invalid schema for tool", false},
		{"flat", `{"type":"error","code":"server_error","message":"busy"}`, "server_error", "busy", true},
		{"empty", `{"type":"error","error":{}}`, "provider_error", "Responses provider returned an error without a message", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintln(w, `data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call"}}`)
				fmt.Fprintln(w, "data: "+tc.event)
			}))
			defer srv.Close()
			got, err := NewResponses("test", openrouter.WithBaseURL(srv.URL)).Sample(t.Context(), model.Request{}, nil)
			var e *model.Error
			if !errors.As(err, &e) || e.Code != tc.code || e.Message != tc.message || e.Transient != tc.transient || e.Raw != "" || e.Usage != nil || len(got.Item.Calls) != 0 {
				t.Fatalf("response=%+v error=%+v", got, err)
			}
		})
	}
}
