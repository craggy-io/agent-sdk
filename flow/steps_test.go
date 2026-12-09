package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

func triageBundle() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Triage
ports:
  in:
    - name: lab
      type: lab
    - name: limit
      type: number
requires: [artifacts.list@1, core.workflows.run@1, notes.get@1]
meta:
  inputs:
    lab: {type: lab, label: Lab}
    limit: {type: number, default: 5}
body:
  kind: graph
  nodes:
    apks:
      node:
        kind: graph.node@1
        title: List APKs
        ports:
          in: [{name: lab, type: lab}]
          out: [{name: apks, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/apks.star}
    check:
      node:
        kind: graph.node@1
        title: Check secrets
        ports:
          in: [{name: apks, type: json}]
          out: [{name: secrets, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/check.star}
    file:
      node:
        kind: graph.node@1
        title: File findings
        ports:
          in: [{name: secrets, type: json}]
          out: [{name: filed, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/file.star}
  edges:
    - {from: self.in.lab, to: apks.in.lab}
    - {from: apks.out.apks, to: check.in.apks}
    - {from: check.out.secrets, to: file.in.secrets}
`,
		"steps/apks.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.call(id = "apks", capability = "artifacts.list@1", bind = {"lab": "lab"}, out = "apks"))
`,
		"steps/check.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.agent(id = "check", agent = "secrets-hunter", prompt = "check.md", input = "apks", out = "secrets"))
`,
		"steps/file.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.workflow(id = "file", workflow = "file-findings", input = "secrets", out = "filed"))
`,
		"check.md": "Check them.",
	}
}

func TestValueInputs(t *testing.T) {
	h, err := triageBundle().Header()
	if err != nil {
		t.Fatal(err)
	}
	if lab := h.Inputs["lab"]; !lab.IsValue() || lab.Type != "lab" || lab.Label != "Lab" {
		t.Fatalf("lab = %+v", lab)
	}
	vals, err := flow.Values(h, map[string]any{"lab": "banking"})
	if err != nil || !reflect.DeepEqual(vals, map[string]any{"lab": "banking", "limit": float64(5)}) {
		t.Fatalf("values = %v, %v", vals, err)
	}
	if _, err := flow.Values(h, nil); err == nil || !strings.Contains(err.Error(), "needs a value for lab") {
		t.Fatalf("missing lab: %v", err)
	}
	if _, err := flow.Values(h, map[string]any{"lab": "x", "nope": 1}); err == nil {
		t.Fatal("an unknown value was taken")
	}
}

func TestNewStepsAreChecked(t *testing.T) {
	served := func(string) bool { return true }
	if probs := flow.Validate(triageBundle(), flow.Env{Served: served, Values: true,
		Agent: func(id string) bool { return id == "secrets-hunter" }, Workflow: func(n string) bool { return n == "file-findings" }}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	studio := flow.Validate(triageBundle(), flow.Env{Host: "Craggy Studio", Served: func(r string) bool { return r != "notes.get@1" }})
	want := []string{
		"requires notes.get@1, which Craggy Studio doesn't offer",
		"input lab is a value, which Craggy Studio doesn't give a run",
		"step check: Craggy Studio runs only agents made for the step, not installed ones",
	}
	got := problems(studio)
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("no %q in:\n%s", w, got)
		}
	}
	harness := problems(flow.Validate(triageBundle(), flow.Env{Values: true, Agent: func(string) bool { return false }, Workflow: func(string) bool { return false }}))
	for _, w := range []string{"step check: no installed agent secrets-hunter", "step file: no installed workflow file-findings"} {
		if !strings.Contains(harness, w) {
			t.Errorf("no %q in:\n%s", w, harness)
		}
	}
}

func problems(ps []flow.Problem) string {
	var msgs []string
	for _, p := range ps {
		msgs = append(msgs, p.Error())
	}
	return strings.Join(msgs, "\n")
}

func TestAgentAndWorkflowSteps(t *testing.T) {
	inputs := map[string]any{"lab": "banking", "limit": 5}
	calls, _, _ := run(t, triageBundle(), inputs, func(c called) any {
		if c.Ref == "artifacts.list@1" {
			return []any{"a.apk"}
		}
		return map[string]any{"status": "done", "value": map[string]any{"count": 2}}
	})
	refs := []string{}
	for _, c := range calls {
		refs = append(refs, c.Ref)
	}
	if strings.Join(refs, " ") != "artifacts.list@1 core.workflows.run@1 core.workflows.run@1" {
		t.Fatalf("calls: %v", refs)
	}
	if a := calls[1].Args["input"].(map[string]any); a["agent"] != "secrets-hunter" {
		t.Fatalf("agent input = %v", a)
	}
	wf := calls[2]
	if wf.Args["workflow"] != "file-findings" || !reflect.DeepEqual(wf.Args["input"], map[string]any{"count": float64(2)}) {
		t.Fatalf("workflow call = %+v", wf)
	}
}

func TestEnvKinds(t *testing.T) {
	studio := flow.Env{Served: func(r string) bool { return r != "core.models.embed@1" }}
	names := map[string]flow.Kind{}
	for _, k := range studio.Kinds() {
		names[k.Name] = k
	}
	if _, ok := names["embed"]; ok {
		t.Error("embed offered where it isn't served")
	}
	if _, ok := names["workflow"]; ok {
		t.Error("workflow offered without installed workflows")
	}
	for _, p := range names["agent"].Params {
		if p.Type == "agent" {
			t.Error("installed agent offered without installed agents")
		}
	}
	harness := flow.Env{Agent: func(string) bool { return true }, Workflow: func(string) bool { return true }}
	if got := len(harness.Kinds()); got != len(flow.Kinds) {
		t.Errorf("harness offers %d of %d kinds", got, len(flow.Kinds))
	}
	if flow.Kinds[2].Params[2].Type != "agent" {
		t.Error("Env.Kinds changed the shared kinds")
	}
}

func TestCallKey(t *testing.T) {
	a := flow.CallKey("x.y@1", json.RawMessage(`{"a":1,"b":[2,3]}`))
	if a != flow.CallKey("x.y@1", json.RawMessage(`{"b":[2,3],"a":1}`)) {
		t.Fatal("key order changed the key")
	}
	if a == flow.CallKey("x.y@1", json.RawMessage(`{"a":2,"b":[2,3]}`)) || a == flow.CallKey("x.z@1", json.RawMessage(`{"a":1,"b":[2,3]}`)) {
		t.Fatal("different calls share a key")
	}
}
