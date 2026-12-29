// Package anthropic is the Claude API provider: it implements
// model.Provider over the Messages API with Anthropic's official Go SDK,
// streaming each sample.
//
// Model IDs are the Claude API's own (claude-sonnet-5-5), not
// OpenRouter's (anthropic/claude-sonnet-5.5): Normalize turns one into the
// other. Thinking blocks travel in Item.Reasoning.Details as the blocks the
// API returned, and are sent back unchanged, as the API requires.
package anthropic

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/craggy-io/agent-sdk/model"
	"github.com/craggy-io/foundation-kit/retryafter"
)

// DefaultMaxOutput is the most a sample may write when a request names no
// limit. Every current Claude model accepts it.
const DefaultMaxOutput = 32000

// Client implements model.Provider against the Claude API.
type Client struct {
	client sdk.Client

	mu     sync.Mutex
	models map[string]model.ModelInfo
}

// Option configures a Client.
type Option func(*[]option.RequestOption)

// WithBaseURL sets the API root (tests).
func WithBaseURL(u string) Option {
	return func(o *[]option.RequestOption) { *o = append(*o, option.WithBaseURL(u)) }
}

// WithHTTPClient sets the HTTP client used for requests.
func WithHTTPClient(h *http.Client) Option {
	return func(o *[]option.RequestOption) { *o = append(*o, option.WithHTTPClient(h)) }
}

// New builds a Client for an API key. The SDK's own retries are off: the
// loop decides what is retried (§5.3).
func New(apiKey string, opts ...Option) *Client {
	ro := []option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(0)}
	for _, o := range opts {
		o(&ro)
	}
	return &Client{client: sdk.NewClient(ro...)}
}

// Normalize turns a model ID into the Claude API's: it drops an
// "anthropic/" prefix and writes a version's dots as dashes, so
// anthropic/claude-sonnet-5.5 is claude-sonnet-5-5.
func Normalize(id string) string {
	id = strings.TrimPrefix(strings.TrimSpace(id), "anthropic/")
	return strings.ReplaceAll(id, ".", "-")
}

// Sample streams one completion (§8). onDelta may be nil.
//
// Claude binds a thinking block to the conversation it was written in,
// system prompt included, and refuses a request that sends one back under
// another. A thread outlives the prompt it began under (an agent's
// definition changes, a plugin is updated), so a request refused for that
// is sent once more without the thinking of earlier answers: the API
// allows a thinking block to be left out, and the thread goes on.
func (c *Client) Sample(ctx context.Context, req model.Request, onDelta func(model.Delta)) (model.Response, error) {
	resp, err := c.sample(ctx, req, onDelta)
	if err == nil || !thinkingUnbound(err) {
		return resp, err
	}
	return c.sample(ctx, withoutThinking(req), onDelta)
}

// thinkingUnbound reports whether err is the API refusing a thinking block
// because the conversation before it is no longer the one it was written
// in. Nothing has been streamed when it is: the request was refused whole.
func thinkingUnbound(err error) bool {
	var e *model.Error
	if !errors.As(err, &e) || e.Status != http.StatusBadRequest {
		return false
	}
	low := strings.ToLower(e.Message)
	return strings.Contains(low, "thinking") && strings.Contains(low, "signature")
}

// withoutThinking is req with no answer's thinking sent back. The items
// are copied: the stored transcript keeps what each answer carried.
func withoutThinking(req model.Request) model.Request {
	items := make([]model.Item, len(req.Items))
	copy(items, req.Items)
	for i := range items {
		if items[i].Kind == model.KindAssistant && items[i].Reasoning != nil && len(items[i].Reasoning.Details) > 0 {
			items[i].Reasoning = &model.Reasoning{Text: items[i].Reasoning.Text}
		}
	}
	req.Items = items
	return req
}

func (c *Client) sample(ctx context.Context, req model.Request, onDelta func(model.Delta)) (model.Response, error) {
	params, err := BuildParams(req)
	if err != nil {
		return model.Response{}, err
	}
	// The request-id header is what a report to Anthropic about this sample
	// quotes; the message ID in the body is not it.
	var httpResp *http.Response
	stream := c.client.Messages.NewStreaming(ctx, params, append(requestOptions(req, params), option.WithResponseInto(&httpResp))...)
	defer stream.Close()
	msg := sdk.Message{}
	calls := map[int64]int{} // content block index → tool call index
	for stream.Next() {
		event := stream.Current()
		if err := msg.Accumulate(event); err != nil {
			return model.Response{}, &model.Error{Code: "bad_stream", Message: err.Error(), Transient: true}
		}
		if onDelta == nil {
			continue
		}
		switch ev := event.AsAny().(type) {
		case sdk.ContentBlockStartEvent:
			if ev.ContentBlock.Type == "tool_use" {
				calls[ev.Index] = len(calls)
			}
		case sdk.ContentBlockDeltaEvent:
			switch ev.Delta.Type {
			case "text_delta":
				onDelta(model.Delta{Kind: "text", Text: ev.Delta.Text})
			case "thinking_delta":
				onDelta(model.Delta{Kind: "reasoning", Text: ev.Delta.Thinking})
			case "input_json_delta":
				onDelta(model.Delta{Kind: "tool_args", Text: ev.Delta.PartialJSON, CallIndex: calls[ev.Index]})
			}
		}
	}
	if err := stream.Err(); err != nil {
		if ctx.Err() != nil {
			return model.Response{}, ctx.Err()
		}
		return model.Response{}, mapError(err)
	}
	resp := toResponse(msg)
	if httpResp != nil {
		resp.RequestID = httpResp.Header.Get("request-id")
	}
	return resp, nil
}

// BuildParams renders a request as the Messages API parameters Sample
// sends.
func BuildParams(req model.Request) (sdk.MessageNewParams, error) {
	if req.WebSearch != nil {
		return sdk.MessageNewParams{}, &model.Error{Code: "invalid_request", Message: "native web search requires the OpenAI Responses provider"}
	}
	id := Normalize(req.Model)
	p := sdk.MessageNewParams{Model: sdk.Model(id), MaxTokens: int64(req.MaxOutputTokens)}
	if p.MaxTokens <= 0 {
		p.MaxTokens = DefaultMaxOutput
	}
	if effort := effortOf(req.Reasoning.Effort); effort != "" && takesEffort(id) {
		p.OutputConfig.Effort = effort
	}
	cache := req.Cache == "auto"
	for _, it := range req.Items {
		if it.Kind == model.KindSystem && it.Text != "" {
			p.System = append(p.System, sdk.TextBlockParam{Text: it.Text})
		}
	}
	if cache && len(p.System) > 0 {
		p.System[len(p.System)-1].CacheControl = sdk.NewCacheControlEphemeralParam()
	}
	if cache {
		// Automatic placement: the newest cacheable block.
		p.CacheControl = sdk.NewCacheControlEphemeralParam()
	}
	if req.ToolChoice != "none" {
		for _, t := range req.Tools {
			p.Tools = append(p.Tools, toolOf(t))
		}
	}
	switch req.ToolChoice {
	case "none":
		p.ToolChoice = sdk.ToolChoiceUnionParam{OfNone: &sdk.ToolChoiceNoneParam{}}
	case "", "auto", "required":
		// Current models refuse a forced choice (any or tool) with a 400,
		// so required is asked for as auto: the loop's prompt steers it.
	}
	p.Messages = messagesOf(req.Items)
	if len(p.Messages) == 0 {
		return p, &model.Error{Code: "invalid_request", Message: "anthropic: a request needs at least one message"}
	}
	return p, nil
}

// requestOptions attaches sampling parameters supported by the Messages API
// (temperature in [0, 1], or top_p when temperature is unset). Claude rejects
// custom sampling parameters alongside thinking/effort output configs, so they
// are omitted when OutputConfig.Effort is active.
func requestOptions(req model.Request, p sdk.MessageNewParams) []option.RequestOption {
	if p.OutputConfig.Effort != "" {
		return nil
	}
	var opts []option.RequestOption
	if req.Temperature != nil {
		temp := *req.Temperature
		if temp < 0 {
			temp = 0
		} else if temp > 1 {
			temp = 1
		}
		opts = append(opts, option.WithJSONSet("temperature", temp))
	} else if req.TopP != nil {
		opts = append(opts, option.WithJSONSet("top_p", *req.TopP))
	}
	return opts
}

// effortOf maps a profile's reasoning effort onto the API's levels.
func effortOf(e string) sdk.OutputConfigEffort {
	switch strings.ToLower(e) {
	case "minimal", "low", "none":
		return sdk.OutputConfigEffortLow
	case "medium":
		return sdk.OutputConfigEffortMedium
	case "high":
		return sdk.OutputConfigEffortHigh
	case "xhigh":
		return sdk.OutputConfigEffortXhigh
	case "max":
		return sdk.OutputConfigEffortMax
	}
	return ""
}

// takesEffort is whether a model accepts output_config.effort: every
// model from Opus 4.5 and Sonnet 4.6 on, and none older.
func takesEffort(id string) bool {
	for _, old := range []string{"claude-3", "claude-haiku-4", "claude-sonnet-4-5", "claude-sonnet-4-0", "claude-sonnet-4-1",
		"claude-sonnet-4-2", "claude-opus-4-0", "claude-opus-4-1", "claude-opus-4-2", "claude-sonnet-4-20", "claude-opus-4-20"} {
		if strings.HasPrefix(id, old) {
			return false
		}
	}
	return true
}

func toolOf(t model.Tool) sdk.ToolUnionParam {
	schema := sdk.ToolInputSchemaParam{}
	var raw map[string]any
	if len(t.Schema) > 0 && json.Unmarshal(t.Schema, &raw) == nil {
		schema.Properties = raw["properties"]
		if req, ok := raw["required"].([]any); ok {
			for _, r := range req {
				if s, ok := r.(string); ok {
					schema.Required = append(schema.Required, s)
				}
			}
		}
		extra := map[string]any{}
		for k, v := range raw {
			if k != "properties" && k != "required" && k != "type" {
				extra[k] = v
			}
		}
		if len(extra) > 0 {
			schema.ExtraFields = extra
		}
	}
	if schema.Properties == nil {
		schema.Properties = map[string]any{}
	}
	tool := sdk.ToolUnionParamOfTool(schema, t.Name)
	if t.Description != "" {
		tool.OfTool.Description = sdk.String(t.Description)
	}
	return tool
}

// messagesOf maps the transcript onto alternating user and assistant
// messages: system items went to the system prompt; user, notice and
// summary items are user text; tool results are tool_result blocks in the
// user message that follows the assistant's calls. Messages of one role in
// a row are merged, results first, as the API requires.
type turn struct {
	user   bool
	blocks []sdk.ContentBlockParamUnion
}

func messagesOf(items []model.Item) []sdk.MessageParam {
	var out []turn
	add := func(user bool, blocks ...sdk.ContentBlockParamUnion) {
		if len(blocks) == 0 {
			return
		}
		if n := len(out); n > 0 && out[n-1].user == user {
			out[n-1].blocks = append(out[n-1].blocks, blocks...)
			return
		}
		out = append(out, turn{user: user, blocks: blocks})
	}
	for _, it := range items {
		switch it.Kind {
		case model.KindUser, model.KindNotice, model.KindSummary:
			if it.Text != "" {
				add(true, sdk.NewTextBlock(it.Text))
			}
		case model.KindToolResult:
			text := it.Text
			if text == "" {
				text = "(no output)"
			}
			block := sdk.NewToolResultBlock(it.CallID, text, it.IsError)
			if n := len(out); n > 0 && out[n-1].user {
				// Results go after the results before them and before any
				// text in the same message.
				content := out[n-1].blocks
				at := 0
				for at < len(content) && content[at].OfToolResult != nil {
					at++
				}
				out[n-1].blocks = append(content[:at:at], append([]sdk.ContentBlockParamUnion{block}, content[at:]...)...)
				continue
			}
			add(true, block)
		case model.KindAssistant:
			var blocks []sdk.ContentBlockParamUnion
			if it.Reasoning != nil {
				blocks = append(blocks, thinkingOf(it.Reasoning.Details)...)
			}
			if it.Text != "" {
				blocks = append(blocks, sdk.NewTextBlock(it.Text))
			}
			for _, c := range it.Calls {
				args := json.RawMessage(c.Args)
				if !c.ArgsOK || !json.Valid(args) {
					args = json.RawMessage("{}")
				}
				blocks = append(blocks, sdk.NewToolUseBlock(c.ID, args, c.Name))
			}
			add(false, blocks...)
		}
	}
	msgs := make([]sdk.MessageParam, 0, len(out))
	for _, t := range out {
		if t.user {
			msgs = append(msgs, sdk.NewUserMessage(t.blocks...))
		} else {
			msgs = append(msgs, sdk.NewAssistantMessage(t.blocks...))
		}
	}
	return msgs
}

// thinkingBlock is a thinking or redacted_thinking block as the API
// returned it, kept in Reasoning.Details.
type thinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

// thinkingOf reads back the thinking blocks a Claude answer carried.
// Details another provider wrote are not Claude's, and are left out.
func thinkingOf(details json.RawMessage) []sdk.ContentBlockParamUnion {
	var blocks []thinkingBlock
	if len(details) == 0 || json.Unmarshal(details, &blocks) != nil {
		return nil
	}
	var out []sdk.ContentBlockParamUnion
	for _, b := range blocks {
		switch {
		case b.Type == "thinking" && b.Signature != "":
			out = append(out, sdk.NewThinkingBlock(b.Signature, b.Thinking))
		case b.Type == "redacted_thinking" && b.Data != "":
			out = append(out, sdk.NewRedactedThinkingBlock(b.Data))
		}
	}
	return out
}

func toResponse(msg sdk.Message) model.Response {
	it := model.Item{Kind: model.KindAssistant, ServedBy: msg.Model}
	var text, reasoning strings.Builder
	var thinking []thinkingBlock
	for _, b := range msg.Content {
		switch b.Type {
		case "text":
			text.WriteString(b.Text)
		case "thinking":
			reasoning.WriteString(b.Thinking)
			thinking = append(thinking, thinkingBlock{Type: "thinking", Thinking: b.Thinking, Signature: b.Signature})
		case "redacted_thinking":
			thinking = append(thinking, thinkingBlock{Type: "redacted_thinking", Data: b.Data})
		case "tool_use":
			args := json.RawMessage(b.Input)
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			it.Calls = append(it.Calls, model.ToolCall{ID: b.ID, Name: b.Name, Args: args, ArgsOK: json.Valid(args)})
		}
	}
	it.Text = text.String()
	if len(thinking) > 0 {
		details, _ := json.Marshal(thinking)
		it.Reasoning = &model.Reasoning{Details: details, Text: reasoning.String()}
	}
	it.Finish = finishOf(msg.StopReason, len(it.Calls) > 0)
	u := msg.Usage
	cached := int(u.CacheReadInputTokens)
	usage := model.Usage{
		// Prompt tokens are every token read: fresh, written to the
		// cache and read from it, as OpenRouter counts them.
		PromptTokens:     int(u.InputTokens+u.CacheCreationInputTokens) + cached,
		CachedTokens:     cached,
		CompletionTokens: int(u.OutputTokens),
		ReasoningTokens:  int(u.OutputTokensDetails.ThinkingTokens),
		Reported: []string{model.UsagePromptTokens, model.UsageCachedTokens, model.UsageCompletionTokens,
			model.UsageReasoningTokens},
	}
	return model.Response{Item: it, ServedModel: msg.Model, GenerationID: msg.ID, Provider: "anthropic", Usage: usage, Refusal: refusalOf(msg)}
}

// refusalOf is the category of a refusal and the API's explanation of it.
func refusalOf(msg sdk.Message) string {
	if msg.StopReason != sdk.StopReasonRefusal {
		return ""
	}
	d := msg.StopDetails
	return strings.Trim(string(d.Category)+": "+d.Explanation, ": ")
}

func finishOf(r sdk.StopReason, calls bool) model.Finish {
	switch r {
	case sdk.StopReasonToolUse:
		if calls {
			return model.FinishToolCalls
		}
		return model.FinishStop
	case sdk.StopReasonEndTurn, sdk.StopReasonStopSequence, sdk.StopReasonPauseTurn:
		return model.FinishStop
	case sdk.StopReasonMaxTokens, sdk.StopReasonModelContextWindowExceeded:
		return model.FinishLength
	case sdk.StopReasonRefusal:
		return model.FinishContentFilter
	}
	return model.FinishMissing
}

// mapError maps an SDK error onto the provider-neutral one (§8).
func mapError(err error) error {
	var apiErr *sdk.Error
	if !errors.As(err, &apiErr) {
		return &model.Error{Code: "network_error", Message: err.Error(), Transient: true}
	}
	e := &model.Error{Status: apiErr.StatusCode, Provider: "anthropic", Raw: apiErr.RawJSON(),
		Transient: model.TransientStatus(apiErr.StatusCode) || apiErr.StatusCode == 529 || apiErr.StatusCode == 500}
	var body struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(apiErr.RawJSON()), &body) == nil {
		e.Code, e.Message = body.Error.Type, body.Error.Message
	}
	if e.Message == "" {
		e.Message = err.Error()
	}
	low := strings.ToLower(e.Message)
	e.ContextExceeded = strings.Contains(low, "prompt is too long") || strings.Contains(low, "context window")
	e.RequestID = apiErr.RequestID
	if apiErr.Response != nil {
		if e.RequestID == "" {
			e.RequestID = apiErr.Response.Header.Get("request-id")
		}
		if d, _ := retryafter.Delay(apiErr.Response.Header.Get("Retry-After"), time.Now()); d > 0 {
			e.RetryAfter = d
		}
	}
	return e
}

// Model returns what the API says of a model (§8): its context window.
// The list is fetched once per client. Prices are not the API's to say.
func (c *Client) Model(ctx context.Context, id string) (model.ModelInfo, error) {
	list, err := c.Models(ctx)
	if err != nil {
		return model.ModelInfo{}, err
	}
	m, ok := list[Normalize(id)]
	if !ok {
		return model.ModelInfo{ID: id}, nil
	}
	return m, nil
}

// Listed is one model the key can use.
type Listed struct {
	ID      string
	Title   string
	Context int
}

// Models lists the models the key can use, by ID, fetched once.
func (c *Client) Models(ctx context.Context) (map[string]model.ModelInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models != nil {
		return c.models, nil
	}
	out := map[string]model.ModelInfo{}
	pager := c.client.Models.ListAutoPaging(ctx, sdk.ModelListParams{})
	for pager.Next() {
		m := pager.Current()
		out[m.ID] = model.ModelInfo{ID: m.ID, ContextWindow: int(m.MaxInputTokens)}
	}
	if err := pager.Err(); err != nil {
		return nil, mapError(err)
	}
	c.models = out
	return out, nil
}

// List lists the models the key can use with their titles, newest first
// as the API orders them.
func (c *Client) List(ctx context.Context) ([]Listed, error) {
	var out []Listed
	pager := c.client.Models.ListAutoPaging(ctx, sdk.ModelListParams{})
	for pager.Next() {
		m := pager.Current()
		out = append(out, Listed{ID: m.ID, Title: m.DisplayName, Context: int(m.MaxInputTokens)})
	}
	if err := pager.Err(); err != nil {
		return nil, mapError(err)
	}
	return out, nil
}
