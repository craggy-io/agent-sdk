package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
	"github.com/craggy-io/graph-services/ir"
)

const researchReview = `kind: core.flow@1
title: Research review
description: Rank candidates, investigate each, a person reviews each, verify what they let through.
archetype: craggy.flow@1
ports:
  in:
    - name: candidates
      type: json
      description: Candidates
  out:
    - name: verified
      type: json
      cardinality: many
requires: []
limits:
  maxUsd: 5
  maxMinutes: 60
meta:
  inputs:
    candidates:
      type: json
      label: Candidates
body:
  kind: graph
  nodes:
    rank:
      node:
        kind: graph.node@1
        title: Rank the candidates
        ports:
          in:
            - name: candidates
              type: json
          out:
            - name: ranked
              type: json
              cardinality: many
        body:
          kind: leaf
          carrier:
            kind: script
            ref: steps/rank.star
    investigate:
      forEach:
        over: rank.out.ranked
        key: id
      gates:
        - at: before-done
          when: {decision: person}
          else: wait
      node:
        kind: graph.node@1
        title: Investigate each
        ports:
          in:
            - name: candidate
              type: json
          out:
            - name: evidence
              type: json
        body:
          kind: leaf
          carrier:
            kind: script
            ref: steps/investigate.star
    verify:
      forEach:
        over: investigate.out.evidence
      node:
        kind: graph.node@1
        title: Verify each one let through
        ports:
          in:
            - name: evidence
              type: json
          out:
            - name: verified
              type: json
        body:
          kind: leaf
          carrier:
            kind: capability
            ref: research.verify@1
            values:
              strict: true
  edges:
    - from: self.in.candidates
      to: rank.in.candidates
    - from: verify.out.verified
      to: self.out.verified
      mode: collect
`

func research() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile:      researchReview,
		"steps/rank.star":        "def run(ctx):\n    return ctx[\"inputs\"][\"candidates\"]\n",
		"steps/investigate.star": "def run(ctx):\n    return {\"id\": ctx[\"inputs\"][\"candidate\"][\"id\"]}\n",
	}
}

func TestAFlowReadsAndRendersItsControl(t *testing.T) {
	b := research()
	n, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	inv := n.Body.Nodes["investigate"]
	invCar := flow.ChildCarrier(inv)
	if invCar == nil || invCar.Kind != flow.RunScript || inv.ForEach == nil || inv.ForEach.Over != "rank.out.ranked" || inv.ForEach.Key != "id" || !flow.ChildAsks(inv) || inv.Gates[0].At != flow.BeforeDone {
		t.Fatalf("investigate: %+v", inv)
	}
	ver := n.Body.Nodes["verify"]
	verCar := flow.ChildCarrier(ver)
	if verCar == nil || verCar.Kind != flow.RunCapability || verCar.Values["strict"] != true || flow.ChildAsks(ver) {
		t.Fatalf("verify: %+v", ver)
	}
	if n.Limits == nil || n.Limits.MaxUSD != 5 {
		t.Fatalf("limits: %+v", n.Limits)
	}
	rendered, err := flow.RenderDefinition(n)
	if err != nil {
		t.Fatal(err)
	}
	again, err := flow.ReadDefinition([]byte(rendered))
	if err != nil {
		t.Fatalf("rendered:\n%s\n%v", rendered, err)
	}
	againRendered, err := flow.RenderDefinition(again)
	if err != nil || againRendered != rendered {
		t.Fatalf("not stable (%v):\n%s\n---\n%s", err, rendered, againRendered)
	}
	if needs := flow.ChildNeeds(n, "verify"); len(needs) != 1 || needs[0] != "investigate" {
		t.Fatalf("verify needs %v", needs)
	}
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	if _, err := b.Program(); err == nil {
		t.Fatal("a flow with gates and capability nodes was made one program")
	}
}

func TestAFlowsControlIsChecked(t *testing.T) {
	cases := []struct{ from, to, want string }{
		{"kind: capability\n            ref: research.verify@1", "kind: \"\"", "carrier kind is required"},
		{"forEach:\n        over: investigate.out.evidence", "forEach:\n        over: nowhere.out.evidence", "unknown child \"nowhere\""},
		{"at: before-done", "at: later", "invalid gate attachment"},
		{"else: wait", "else: later", "invalid gate else action"},
		{"maxUsd: 5", "maxUsd: -5", "maxUsd must be finite and >= 0"},
		{"ref: research.verify@1", "ref: Verify", "is not a capability"},
		{"kind: capability\n            ref: research.verify@1", "kind: flow\n            ref: craggy.research/verify@sha256:ab", ""},
		{"kind: capability\n            ref: research.verify@1", "kind: agent", "says its goal or agent ref"},
	}
	for _, c := range cases {
		b := research()
		b[flow.DefinitionFile] = strings.Replace(researchReview, c.from, c.to, 1)
		probs := flow.Validate(b, flow.Env{Values: true})
		got := problems(probs)
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%q -> %q: want %q, got %q", c.from, c.to, c.want, got)
		}
	}
	b := research()
	if probs := flow.Validate(b, flow.Env{Values: true, Runs: []string{flow.RunScript}}); len(probs) != 1 || !strings.Contains(probs[0].Message, "doesn't run") {
		t.Fatalf("a host that runs scripts alone: %v", probs)
	}
}

func TestEditsKeepAFlowsWiringWhole(t *testing.T) {
	b := research()
	renamed, _, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "investigate", Set: map[string]json.RawMessage{"id": json.RawMessage(`"inspect"`)}}})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := renamed.Definition()
	if n.Body.Nodes["verify"].ForEach.Over != "inspect.out.evidence" {
		t.Fatalf("verify repeats over %q", n.Body.Nodes["verify"].ForEach.Over)
	}
	removed, _, err := flow.Apply(b, []flow.Op{{Op: "remove", ID: "verify"}})
	if err != nil {
		t.Fatal(err)
	}
	if probs := flow.Validate(removed, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("after removing verify: %v", probs)
	}
	rn, _ := removed.Definition()
	if len(rn.Body.Edges) != 1 {
		t.Fatalf("expected incident edge to verify to be removed, got %+v", rn.Body.Edges)
	}
}

func TestAFlowOverTheLabReadsAndChecks(t *testing.T) {
	b, err := flow.ReadDir("testdata/android-assessment")
	if err != nil {
		t.Fatal(err)
	}
	n, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	so, df := n.Body.Nodes["shared-objects"], n.Body.Nodes["dangerous-functions"]
	if flow.ChildCarrier(so).Kind != flow.RunStation || so.Inline.Kind != ir.StationKind.ID().String() ||
		df.ForEach == nil || df.ForEach.Over != "shared-objects.out.table" || df.ForEach.Key != "path" ||
		flow.ChildCarrier(df).Kind != flow.RunAgent {
		t.Fatalf("nodes: %+v %+v", so, df)
	}
	if needs := flow.ChildNeeds(n, "dangerous-functions"); len(needs) != 1 || needs[0] != "shared-objects" {
		t.Fatalf("needs: %v", needs)
	}
	rendered, err := flow.RenderDefinition(n)
	if err != nil {
		t.Fatal(err)
	}
	again, err := flow.ReadDefinition([]byte(rendered))
	if err != nil {
		t.Fatalf("roundtrip decode: %v\n%s", err, rendered)
	}
	againRendered, err := flow.RenderDefinition(again)
	if err != nil || againRendered != rendered {
		t.Fatalf("not stable: %v\n%s", err, rendered)
	}
	if len(n.Ports.In) != 1 || n.Version != 7 || len(flow.ChildCarrier(n.Body.Nodes["research"]).Guidance) != 3 {
		t.Fatalf("flow: %+v", n)
	}
}
