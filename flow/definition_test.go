package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/craggy-io/agent-sdk/flow"
	"github.com/craggy-io/graph-services/edit"
	"github.com/craggy-io/graph-services/ir"
)

// evidence is a two-step canonical core.flow@1 bundle: summarize is listed
// first in body.nodes, but edges wire collect -> summarize, so collect runs first.
func evidence() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Evidence review
archetype: craggy.flow@1
ports:
  in:
    - name: component
      type: text
      description: Component
  out:
    - name: summary
      type: text
requires: [core.packs.write@1]
meta:
  inputs:
    component:
      type: text
      label: Component
      default: HTTP parser
body:
  kind: graph
  nodes:
    summarize:
      node:
        kind: graph.node@1
        title: Summarize evidence
        ports:
          in:
            - name: evidence
              type: json
            - name: where
              type: text
          out:
            - name: result
              type: text
        body:
          kind: leaf
          carrier:
            kind: script
            ref: steps/summarize.star
    collect:
      node:
        kind: graph.node@1
        title: Collect evidence
        ports:
          in:
            - name: component
              type: text
          out:
            - name: notes
              type: json
            - name: component
              type: text
        body:
          kind: leaf
          carrier:
            kind: script
            ref: steps/collect.star
  edges:
    - from: self.in.component
      to: collect.in.component
    - from: collect.out.notes
      to: summarize.in.evidence
    - from: collect.out.component
      to: summarize.in.where
    - from: summarize.out.result
      to: self.out.summary
`,
		"steps/collect.star": `def run(ctx):
    c = ctx["inputs"]["component"]
    return {"component": c, "notes": ["parses " + c, "cites RFC 9110"]}
`,
		"steps/summarize.star": `def run(ctx):
    notes = ctx["inputs"]["evidence"]
    text = ctx["inputs"]["where"] + ": " + "; ".join(notes)
    call("core.packs.write@1", path = "summary.txt", text = text)
    return text
`,
	}
}

func TestADefinitionRunsItsStepsInTheOrderItsWiringNeeds(t *testing.T) {
	b := evidence()
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	calls, events, out := run(t, b, map[string]any{"component": "HTTP parser"}, func(called) any { return map[string]any{} })
	want := []called{{Ref: "core.packs.write@1", Args: map[string]any{"path": "summary.txt", "text": "HTTP parser: parses HTTP parser; cites RFC 9110"}}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %+v", calls)
	}
	var order []string
	for _, ev := range events {
		if ev.Step != "" {
			order = append(order, ev.Step)
		}
	}
	if strings.Join(order, " ") != "collect summarize" {
		t.Fatalf("ran %v", order)
	}
	if got := out.(*starlark.Dict).String(); got != `{"collect": 1, "summarize": 1}` {
		t.Fatalf("run returned %s", got)
	}
	// after orders steps that take nothing from each other.
	b["steps/first.star"] = "def run(ctx):\n    return None\n"
	b, _, err := flow.ApplyCommands(b, []edit.Command{
		{
			Op:        edit.OpInsert,
			NewNodeID: "first",
			NewNode: &ir.ChildNode{
				ID: "first",
				Inline: &ir.Node{
					Kind:  "graph.node@1",
					Title: "First",
					Body: ir.Body{
						Kind:    ir.BodyLeaf,
						Carrier: &ir.Carrier{Kind: flow.RunScript, Ref: "steps/first.star"},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	col := n.Body.Nodes["collect"]
	col.After = []string{"first"}
	n.Body.Nodes["collect"] = col
	b[flow.DefinitionFile], err = flow.RenderDefinition(n)
	if err != nil {
		t.Fatal(err)
	}
	_, events, _ = run(t, b, map[string]any{"component": "x"}, func(called) any { return map[string]any{} })
	order = nil
	for _, ev := range events {
		if ev.Step != "" {
			order = append(order, ev.Step)
		}
	}
	if strings.Join(order, " ") != "first collect summarize" {
		t.Fatalf("ran %v", order)
	}
}

func TestADefinitionReadsAndWritesBack(t *testing.T) {
	n, err := evidence().Definition()
	if err != nil {
		t.Fatal(err)
	}
	h := flow.HeaderFromNode(n)
	if n.Title != "Evidence review" || len(n.Body.Nodes) != 2 || h.Inputs["component"].Default != "HTTP parser" {
		t.Fatalf("read %+v", n)
	}
	rendered, err := flow.RenderDefinition(n)
	if err != nil {
		t.Fatal(err)
	}
	again, err := flow.ReadDefinition([]byte(rendered))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(n.ChildOrder(), again.ChildOrder()) || len(again.Body.Edges) != len(n.Body.Edges) {
		t.Fatalf("written back differently:\n%s", rendered)
	}
	// Legacy fields (steps, inputs, follows) are strictly rejected.
	for _, legacyYAML := range []string{
		"kind: core.flow@1\ntitle: x\nsteps: []\n",
		"kind: core.flow@1\ntitle: x\ninputs: {}\nbody:\n  kind: graph\n",
		"title: x\nbody:\n  kind: graph\n",
	} {
		if _, err := flow.ReadDefinition([]byte(legacyYAML)); err == nil {
			t.Fatalf("accepted invalid/legacy YAML: %s", legacyYAML)
		}
	}
}

func TestEditsChangeTheDefinitionOrOneScript(t *testing.T) {
	b := evidence()
	set := func(k, v string) map[string]json.RawMessage { return map[string]json.RawMessage{k: json.RawMessage(v)} }
	changed := func(before, after flow.Bundle) []string {
		var out []string
		for p := range after {
			if before[p] != after[p] {
				out = append(out, p)
			}
		}
		for p := range before {
			if _, ok := after[p]; !ok {
				out = append(out, p)
			}
		}
		return out
	}

	// Rewire edge using graph-services/edit.
	wired, summary, err := flow.ApplyCommands(b, []edit.Command{
		{
			Op:      edit.OpRewire,
			OldEdge: &ir.Edge{From: "collect.out.component", To: "summarize.in.where"},
			Edge:    &ir.Edge{From: "self.in.component", To: "summarize.in.where"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := changed(b, wired); !reflect.DeepEqual(got, []string{flow.DefinitionFile}) || !strings.Contains(wired[flow.DefinitionFile], "from: self.in.component") {
		t.Fatalf("rewiring changed %v (%s):\n%s", got, summary, wired[flow.DefinitionFile])
	}

	// Script file edit touches only that script.
	text := strings.Replace(b["steps/summarize.star"], `"; "`, `" | "`, 1)
	rescripted, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: "steps/summarize.star", Text: &text}})
	if err != nil {
		t.Fatal(err)
	}
	if got := changed(b, rescripted); !reflect.DeepEqual(got, []string{"steps/summarize.star"}) {
		t.Fatalf("a script edit changed %v", got)
	}

	// Rename follows edges onto the new child ID.
	renamed, _, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "collect", Set: set("id", `"gather"`)}})
	if err != nil {
		t.Fatal(err)
	}
	rn, _ := renamed.Definition()
	if _, ok := rn.Body.Nodes["gather"]; !ok {
		t.Fatalf("rename missing gather:\n%s", renamed[flow.DefinitionFile])
	}
	foundEdge := false
	for _, e := range rn.Body.Edges {
		if e.From == "gather.out.component" && e.To == "summarize.in.where" {
			foundEdge = true
		}
	}
	if !foundEdge {
		t.Fatalf("rename did not rewrite edge: %+v", rn.Body.Edges)
	}

	// Insert + Wrap + Unwrap + Remove via graph-services/edit.
	added, _, err := flow.ApplyCommands(b, []edit.Command{
		{
			Op:        edit.OpInsert,
			NewNodeID: "publish",
			NewNode: &ir.ChildNode{
				ID: "publish",
				Inline: &ir.Node{
					Kind:  "graph.node@1",
					Title: "Publish",
					Ports: ir.PortSet{In: []ir.Port{{Name: "summary", Type: "text"}}},
					Body: ir.Body{
						Kind:    ir.BodyLeaf,
						Carrier: &ir.Carrier{Kind: flow.RunScript, Ref: "steps/publish.star"},
					},
				},
			},
		},
		{
			Op:   edit.OpRewire,
			Edge: &ir.Edge{From: "summarize.out.result", To: "publish.in.summary"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(added["steps/publish.star"], `summary = ctx["inputs"]["summary"]`) {
		t.Fatalf("template:\n%s", added["steps/publish.star"])
	}
	if probs := flow.Validate(added, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}

	// Wrap collect+summarize into a composite child node, then Unwrap it back.
	wrapped, _, err := flow.ApplyCommands(added, []edit.Command{
		{Op: edit.OpWrap, Selected: []string{"collect", "summarize"}, NewNodeID: "pipeline_core", Target: "Core"},
	})
	if err != nil {
		t.Fatal(err)
	}
	wn, _ := wrapped.Definition()
	if wn.Body.Nodes["pipeline_core"].Inline == nil || len(wn.Body.Nodes["pipeline_core"].Inline.Body.Nodes) != 2 {
		t.Fatalf("wrap failed: %+v", wn.Body.Nodes)
	}
	unwrapped, _, err := flow.ApplyCommands(wrapped, []edit.Command{
		{Op: edit.OpUnwrap, Target: "pipeline_core"},
	})
	if err != nil {
		t.Fatal(err)
	}
	un, _ := unwrapped.Definition()
	if _, ok := un.Body.Nodes["collect"]; !ok {
		t.Fatalf("unwrap missing collect: %+v", un.Body.Nodes)
	}

	removed, _, err := flow.ApplyCommands(added, []edit.Command{
		{Op: edit.OpRemove, Target: "publish"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := removed["steps/publish.star"]; ok {
		t.Fatal("remove left the script")
	}

	// flow.yaml written as source is checked, and kept as written.
	bad := "kind: core.flow@1\ntitle: x\nnope: 1\nbody:\n  kind: graph\n"
	if _, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: flow.DefinitionFile, Text: &bad}}); err == nil {
		t.Fatal("a broken flow.yaml was taken")
	}
	good := "# kept\n" + b[flow.DefinitionFile]
	src, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: flow.DefinitionFile, Text: &good}})
	if err != nil || src[flow.DefinitionFile] != good {
		t.Fatalf("source edit: %v", err)
	}
}

func TestADefinitionIsChecked(t *testing.T) {
	cases := []struct{ file, from, to, want string }{
		{flow.DefinitionFile, "from: collect.out.notes", "from: nothing.out.notes", "unknown source child"},
		{flow.DefinitionFile, "from: self.in.component", "from: self.in.missing", "unknown self input port"},
		{flow.DefinitionFile, "      to: collect.in.component\n", "      to: collect.in.component\n    - from: summarize.out.result\n      to: collect.in.component\n", "cycle"},
		{flow.DefinitionFile, "ref: steps/collect.star", "ref: steps/gone.star", "its script steps/gone.star doesn't exist"},
		{"steps/collect.star", "def run(ctx):", "def go(ctx):", "defines run(ctx)"},
		{"steps/summarize.star", `call("core.packs.write@1"`, `call("artifacts.put@1"`, "calls artifacts.put@1: add it to requires"},
	}
	for _, tc := range cases {
		b := evidence()
		b[tc.file] = strings.Replace(b[tc.file], tc.from, tc.to, 1)
		probs := flow.Validate(b, flow.Env{Values: true})
		if len(probs) == 0 || !strings.Contains(problems(probs), tc.want) {
			t.Errorf("%s -> %s: problems %v, want %q", tc.from, tc.to, probs, tc.want)
		}
	}
}

func TestTheProgramIsMadeFromTheDefinition(t *testing.T) {
	b := evidence()
	p, err := b.Program()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`load("steps/collect.star", _step_0 = "run")`,
		`load("steps/summarize.star", _step_1 = "run")`,
		`{"id": "summarize", "title": "Summarize evidence", "inputs": [["evidence", "collect.notes"], ["where", "collect.component"]]}`,
		`return flow.run_pipeline(ctx, PLAN, {"collect": _step_0, "summarize": _step_1})`,
	} {
		if !strings.Contains(p, want) {
			t.Fatalf("no %s in:\n%s", want, p)
		}
	}
	h, err := b.Header()
	if err != nil || h.Title != "Evidence review" || h.InputOrder[0] != "component" {
		t.Fatalf("header %+v %v", h, err)
	}
}
