package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/model"
)

// sse writes the events of one streamed answer: thinking, text and a tool
// call.
func sse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	events := []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5-5","content":[],"stop_reason":null,"usage":{"input_tokens":10,"cache_read_input_tokens":90,"cache_creation_input_tokens":0,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Let me look."}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig1"}}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Checking."}}`,
		`{"type":"content_block_stop","index":1}`,
		`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"tu_1","name":"labs_list","input":{}}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"page\":"}}`,
		`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"2}"}}`,
		`{"type":"content_block_stop","index":2}`,
		`{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":42}}`,
		`{"type":"message_stop"}`,
	}
	for _, e := range events {
		var head struct{ Type string }
		_ = json.Unmarshal([]byte(e), &head)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, e)
	}
}

func TestSampleMapsRequestAndAnswer(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("request to %s with %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		sse(w)
	}))
	defer srv.Close()

	c := New("k", WithBaseURL(srv.URL))
	details, _ := json.Marshal([]thinkingBlock{{Type: "thinking", Thinking: "before", Signature: "s0"}})
	req := model.Request{
		Model: "anthropic/claude-sonnet-5.5", Cache: "auto", Reasoning: model.ReasoningCfg{Effort: "high"},
		Tools: []model.Tool{{Name: "labs_list", Description: "List labs", Schema: json.RawMessage(`{"type":"object","properties":{"page":{"type":"integer"}},"required":["page"],"additionalProperties":false}`)}},
		Items: []model.Item{
			{Kind: model.KindSystem, Text: "You help."},
			{Kind: model.KindUser, Text: "List my labs."},
			{Kind: model.KindAssistant, Reasoning: &model.Reasoning{Details: details}, Calls: []model.ToolCall{
				{ID: "a", Name: "labs_list", Args: json.RawMessage(`{"page":1}`), ArgsOK: true},
				{ID: "b", Name: "labs_list", Args: json.RawMessage(`{"page":2}`), ArgsOK: true}}},
			{Kind: model.KindToolResult, CallID: "a", Text: "one"},
			{Kind: model.KindToolResult, CallID: "b", Text: ""},
			{Kind: model.KindNotice, Text: "Keep going."},
		},
	}
	var deltas []model.Delta
	resp, err := c.Sample(context.Background(), req, func(d model.Delta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatal(err)
	}

	if body["model"] != "claude-sonnet-5-5" || body["stream"] != true {
		t.Errorf("model %v stream %v", body["model"], body["stream"])
	}
	if oc, _ := body["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Errorf("output_config %v", body["output_config"])
	}
	if _, ok := body["cache_control"]; !ok {
		t.Error("no automatic cache breakpoint")
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("%d messages: %v", len(msgs), msgs)
	}
	thinking := msgs[1].(map[string]any)["content"].([]any)[0].(map[string]any)
	if thinking["type"] != "thinking" || thinking["signature"] != "s0" {
		t.Errorf("thinking block not sent back: %v", thinking)
	}
	last := msgs[2].(map[string]any)["content"].([]any)
	var kinds []string
	for _, b := range last {
		m := b.(map[string]any)
		kinds = append(kinds, fmt.Sprint(m["type"], ":", m["tool_use_id"]))
	}
	if got := strings.Join(kinds, " "); got != "tool_result:a tool_result:b text:<nil>" {
		t.Errorf("last user message holds %s", got)
	}
	tool := body["tools"].([]any)[0].(map[string]any)
	if schema := tool["input_schema"].(map[string]any); schema["additionalProperties"] != false {
		t.Errorf("schema lost a keyword: %v", schema)
	}

	it := resp.Item
	if it.Text != "Checking." || it.Finish != model.FinishToolCalls || len(it.Calls) != 1 {
		t.Fatalf("item %+v", it)
	}
	if c := it.Calls[0]; c.ID != "tu_1" || string(c.Args) != `{"page":2}` || !c.ArgsOK {
		t.Errorf("call %+v", c)
	}
	if it.Reasoning == nil || it.Reasoning.Text != "Let me look." || !strings.Contains(string(it.Reasoning.Details), "sig1") {
		t.Errorf("reasoning %+v", it.Reasoning)
	}
	if u := resp.Usage; u.PromptTokens != 100 || u.CachedTokens != 90 || u.CompletionTokens != 42 {
		t.Errorf("usage %+v", u)
	}
	if resp.ServedModel != "claude-sonnet-5-5" || resp.Provider != "anthropic" {
		t.Errorf("served %q by %q", resp.ServedModel, resp.Provider)
	}
	var args string
	for _, d := range deltas {
		if d.Kind == "tool_args" {
			args += d.Text
		}
	}
	if args != `{"page":2}` {
		t.Errorf("streamed args %q", args)
	}
}

func TestErrorsAreMapped(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.Header().Set("request-id", "req_err")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`)
	}))
	defer srv.Close()
	_, err := New("k", WithBaseURL(srv.URL)).Sample(context.Background(),
		model.Request{Model: "claude-haiku-5-5", Items: []model.Item{{Kind: model.KindUser, Text: "hi"}}}, nil)
	var me *model.Error
	if !errors.As(err, &me) || me.Status != 429 || !me.Retryable() || me.Code != "rate_limit_error" || me.RetryAfter == 0 || me.RequestID != "req_err" {
		t.Fatalf("error %#v", err)
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"anthropic/claude-opus-5.5": "claude-opus-5-5", "claude-haiku-5-5": "claude-haiku-5-5"} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q", in, got)
		}
	}
}

func TestSampleSendsTemperatureWhenNoEffort(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		sse(w)
	}))
	defer srv.Close()

	temp := 1.4 // clamped to Anthropic's [0, 1] range
	_, err := New("k", WithBaseURL(srv.URL)).Sample(context.Background(), model.Request{
		Model: "anthropic/claude-haiku-4-5", Temperature: &temp,
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if body["temperature"] != float64(1) {
		t.Fatalf("expected clamped temperature=1, got %v", body["temperature"])
	}

	// With effort enabled, temperature is omitted to avoid Anthropic 400s.
	body = nil
	temp2 := 0.5
	_, err = New("k", WithBaseURL(srv.URL)).Sample(context.Background(), model.Request{
		Model: "anthropic/claude-sonnet-5.5", Reasoning: model.ReasoningCfg{Effort: "high"}, Temperature: &temp2,
		Items: []model.Item{{Kind: model.KindUser, Text: "hi"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := body["temperature"]; ok {
		t.Fatalf("expected temperature omitted when output_config.effort is set: %v", body)
	}
}

// TestLive asks the real API, when ANTHROPIC_API_KEY is set.
func TestLive(t *testing.T) {
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" || os.Getenv("AGENT_SDK_LIVE") == "" {
		t.Skip("set ANTHROPIC_API_KEY and AGENT_SDK_LIVE=1")
	}
	resp, err := New(key).Sample(context.Background(), model.Request{Model: "claude-haiku-5-5", MaxOutputTokens: 200,
		Items: []model.Item{{Kind: model.KindUser, Text: "Say hi in one word."}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Item.Text == "" || resp.Usage.CompletionTokens == 0 {
		t.Fatalf("%+v", resp)
	}
}

// A thinking block the API refuses as written in another conversation (the
// system prompt has changed since) is left out and the request sent again.
func TestSampleDropsThinkingBoundToAnotherConversation(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		bodies = append(bodies, body)
		if len(bodies) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid `+"`signature` in `thinking`"+` block. The block is bound to a different conversation."}}`)
			return
		}
		sse(w)
	}))
	defer srv.Close()
	details, _ := json.Marshal([]thinkingBlock{{Type: "thinking", Thinking: "before", Signature: "s0"}})
	items := []model.Item{
		{Kind: model.KindSystem, Text: "new prompt"},
		{Kind: model.KindUser, Text: "hi"},
		{Kind: model.KindAssistant, Text: "hello", Reasoning: &model.Reasoning{Details: details}},
		{Kind: model.KindUser, Text: "again"},
	}
	resp, err := New("k", WithBaseURL(srv.URL)).Sample(context.Background(), model.Request{Model: "claude-sonnet-5-5", Items: items}, nil)
	if err != nil {
		t.Fatalf("Sample: %v", err)
	}
	if resp.Item.Text != "Checking." {
		t.Errorf("answer %q", resp.Item.Text)
	}
	if len(bodies) != 2 {
		t.Fatalf("%d requests, want 2", len(bodies))
	}
	first := bodies[0]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	second := bodies[1]["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if first[0].(map[string]any)["type"] != "thinking" {
		t.Errorf("first request sent no thinking: %v", first)
	}
	if len(second) != 1 || second[0].(map[string]any)["type"] != "text" {
		t.Errorf("second request still carries thinking: %v", second)
	}
	if items[2].Reasoning == nil || len(items[2].Reasoning.Details) == 0 {
		t.Error("the caller's items were changed")
	}
}

// A refusal must keep its category: it decides whether an access programme,
// another prompt or nothing at all would help.
func TestRefusalKeepsItsCategory(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", "req_refused")
		for _, e := range []string{
			`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6","content":[],"stop_reason":null,"usage":{"input_tokens":10,"output_tokens":1}}}`,
			`{"type":"message_delta","delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"why"}},"usage":{"output_tokens":2}}`,
			`{"type":"message_stop"}`,
		} {
			var head struct{ Type string }
			_ = json.Unmarshal([]byte(e), &head)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", head.Type, e)
		}
	}))
	defer srv.Close()
	resp, err := New("k", WithBaseURL(srv.URL)).Sample(context.Background(), model.Request{
		Model: "claude-opus-5-6", Items: []model.Item{{Kind: model.KindUser, Text: "x"}}}, nil)
	if err != nil || resp.Item.Finish != model.FinishContentFilter || resp.Refusal != "cyber: why" {
		t.Fatalf("finish %q, refusal %q, err %v", resp.Item.Finish, resp.Refusal, err)
	}
	// A false-positive report to Anthropic quotes the request ID.
	if resp.RequestID != "req_refused" {
		t.Fatalf("request ID %q", resp.RequestID)
	}
}
