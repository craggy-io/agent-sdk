package host_test

import (
	"context"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/agentdef"
	"github.com/craggy-io/agent-sdk/agenttest"
	"github.com/craggy-io/agent-sdk/host"
	"github.com/craggy-io/agent-sdk/model"
	tracemem "github.com/craggy-io/agent-sdk/trace/memory"
)

func TestWithAgentsDynamicDelegationScopedToRun(t *testing.T) {
	ctx := context.Background()
	leadSteps := 0
	var prov model.Provider = funcProvider(func(_ context.Context, req model.Request) (model.Response, error) {
		sys := ""
		if len(req.Items) > 0 {
			sys = req.Items[0].Text
		}
		if strings.Contains(sys, "You are webview-hunter.") {
			return agenttest.TextResponse("found-xss"), nil
		}
		leadSteps++
		switch leadSteps {
		case 1:
			return agenttest.CallsResponse(toolCall("c1", "agent", map[string]any{"name": "webview-hunter", "task": "check webview"})), nil
		case 2:
			if strings.Contains(lastToolResult(req), "found-xss") {
				return agenttest.TextResponse("Lead confirmed: found-xss"), nil
			}
			return agenttest.TextResponse("Lead got unexpected: " + lastToolResult(req)), nil
		case 3:
			return agenttest.CallsResponse(toolCall("c2", "agent", map[string]any{"name": "webview-hunter", "task": "check webview"})), nil
		default:
			for i := len(req.Items) - 1; i >= 0; i-- {
				if req.Items[i].Kind == model.KindToolResult && req.Items[i].IsError {
					return agenttest.TextResponse("Not available outside trial"), nil
				}
			}
			return agenttest.TextResponse("Unexpectedly succeeded"), nil
		}
	})

	s := openTest(t, prov, tracemem.New(), nil)

	leadDef := &agentdef.Definition{
		Name:        "lead",
		Extends:     "solo",
		Description: "Lead agent",
		Prompt:      []agentdef.PromptEntry{{Name: "lead", Text: "You are lead."}},
		Delegates:   []string{"*"},
	}
	specialistDef := &agentdef.Definition{
		Name:        "webview-hunter",
		Extends:     "solo",
		Description: "Hunts WebView vulnerabilities",
		Prompt:      []agentdef.PromptEntry{{Name: "webview-hunter", Text: "You are webview-hunter."}},
	}

	// Run 1: WithAgents makes webview-hunter callable by lead via the agent delegation tool.
	res1, err := s.RunAgent(ctx, leadDef, "audit app", host.WithAgents(specialistDef))
	if err != nil {
		t.Fatalf("RunAgent with WithAgents: %v", err)
	}
	if !strings.Contains(res1.Text, "found-xss") {
		t.Fatalf("expected delegated result found-xss, got %q", res1.Text)
	}

	// Run 2: Without WithAgents, webview-hunter is NOT visible (zero leak across runs/labs).
	res2, err := s.RunAgent(ctx, leadDef, "audit app baseline")
	if err != nil {
		t.Fatalf("RunAgent without WithAgents: %v", err)
	}
	if !strings.Contains(res2.Text, "Not available outside trial") {
		t.Fatalf("expected dynamic agent to be isolated from baseline run, got %q", res2.Text)
	}
}

type funcProvider func(context.Context, model.Request) (model.Response, error)

func (f funcProvider) Sample(ctx context.Context, req model.Request, _ func(model.Delta)) (model.Response, error) {
	return f(ctx, req)
}

func (f funcProvider) Model(_ context.Context, id string) (model.ModelInfo, error) {
	return model.ModelInfo{ID: id}, nil
}
