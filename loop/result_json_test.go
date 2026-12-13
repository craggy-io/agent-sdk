package loop_test

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/agenttest"
	"github.com/craggy-io/agent-sdk/loop"
	"github.com/craggy-io/agent-sdk/model"
)

// recordProvider calls the tool that answers with a large record, then
// asks result_read for what each of asks names, then finishes.
type recordProvider struct {
	requests []model.Request
	asks     []string // result_read arguments, with %q for the handle
	handle   string
}

func (p *recordProvider) Sample(_ context.Context, req model.Request, _ func(model.Delta)) (model.Response, error) {
	p.requests = append(p.requests, req)
	n := len(p.requests)
	if n == 1 {
		return agenttest.CallsResponse(call("a", "experiment", `{}`)), nil
	}
	if n == 2 {
		last := req.Items[len(req.Items)-1]
		m := regexp.MustCompile(`result_read\(handle="(r_[^"]+)"`).FindStringSubmatch(last.Text)
		if m == nil {
			return model.Response{}, fmt.Errorf("no spill handle in result: %q", last.Text)
		}
		p.handle = m[1]
	}
	if i := n - 2; i < len(p.asks) {
		return agenttest.CallsResponse(call(fmt.Sprintf("r%d", i), "result_read", fmt.Sprintf(p.asks[i], p.handle))), nil
	}
	return agenttest.TextResponse("done"), nil
}

func (p *recordProvider) Model(_ context.Context, id string) (model.ModelInfo, error) {
	return model.ModelInfo{ID: id, ContextWindow: 128000}, nil
}

// A record too large for the context is cut, and the field the agent
// called the tool for is in the middle of what the tool captured: paging
// at guessed offsets reaches the captures. The cut result says what the
// record is made of, and result_read returns one part of it by its path
// or says where a text is.
func TestALargeRecordIsReadByItsParts(t *testing.T) {
	record := map[string]any{
		"protocol": "android.backup-path@1",
		"attempts": []any{
			map[string]any{"kind": "control", "state": "completed", "capture": strings.Repeat("c", 6000)},
			map[string]any{"kind": "trial", "state": "completed", "reasons": []any{"canary_in_backup"},
				"decision": map[string]any{"released": true, "path": "apps/com.example/f/canary.txt"},
				"capture":  strings.Repeat("t", 6000)},
		},
		"storage": strings.Repeat("s", 9000),
	}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	ft := newFakeTools().add("experiment", "read-only", `{"type":"object"}`,
		func(context.Context, json.RawMessage) (model.ToolResult, error) {
			return model.ToolResult{Text: string(raw)}, nil
		})
	prov := &recordProvider{asks: []string{
		`{"handle":%q,"path":"attempts.1.decision"}`,
		`{"handle":%q,"path":"attempts[1].state"}`,
		`{"handle":%q,"find":"canary_in_backup"}`,
		`{"handle":%q,"path":"attempts.1"}`,
		`{"handle":%q,"path":"attempts.1.verdict"}`,
		`{"handle":%q,"path":"attempts.7"}`,
	}}
	h, res := runLoop(t, prov, ft, loop.Policy{ToolResultBytes: 1200}, nil)
	if res.Status != "done" {
		t.Fatalf("status=%q", res.Status)
	}
	rs := resultsOf(h)
	if len(rs) != 7 {
		t.Fatalf("results=%d", len(rs))
	}
	cut := rs[0].Text
	if len(cut) > 1500 {
		t.Errorf("the cut result is %d bytes, over its limit", len(cut))
	}
	for _, want := range []string{"elided", "path=", "attempts: array of 2, [0] is object {capture, kind, state}", "storage: string (8.8 KB)", "protocol: string"} {
		if !strings.Contains(cut, want) {
			t.Errorf("the cut result does not say %q:\n%s", want, cut)
		}
	}
	if got := rs[1].Text; !strings.Contains(got, `"released":true`) || !strings.Contains(got, "canary.txt") {
		t.Errorf("attempts.1.decision = %q", got)
	}
	if got := rs[2].Text; got != "completed" {
		t.Errorf("attempts[1].state = %q", got)
	}
	if got := rs[3].Text; !strings.Contains(got, "1 time(s)") || !strings.Contains(got, "offset ") || !strings.Contains(got, `"reasons":["canary_in_backup"]`) {
		t.Errorf("find = %q", got)
	}
	// A part that is itself too large is paged, and says what it holds.
	if got := rs[4].Text; !strings.Contains(got, "attempts.1 is ") || !strings.Contains(got, "decision: object {path, released}") || len(got) > 1700 {
		t.Errorf("attempts.1 = (%d bytes) %q", len(got), got)
	}
	// A path that leads nowhere says what is there instead.
	if got := rs[5].Text; !rs[5].IsError || !strings.Contains(got, `attempts.1 has no \"verdict\"`) && !strings.Contains(got, `attempts.1 has no "verdict"`) || !strings.Contains(got, "decision") {
		t.Errorf("a member that is not there: %v %q", rs[5].IsError, got)
	}
	if got := rs[6].Text; !rs[6].IsError || !strings.Contains(got, "array of 2") {
		t.Errorf("an element that is not there: %v %q", rs[6].IsError, got)
	}
}
