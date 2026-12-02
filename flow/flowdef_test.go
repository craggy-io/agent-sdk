package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

const researchReview = `kind: core.flow@1
title: Research review
description: Rank candidates, investigate each, a person reviews each, verify what they let through.
inputs:
  candidates: {type: json, label: Candidates}
outputs:
  verified: verify
requires: []
limits: {usd: 5, minutes: 60}
steps:
  - id: rank
    title: Rank the candidates
    carrier: {script: steps/rank.star}
    inputs: {candidates: input.candidates}
  - id: investigate
    title: Investigate each
    carrier: {script: steps/investigate.star}
    forEach: rank
    key: id
    inputs: {candidate: item}
    gates:
      - {at: before-done, when: {decision: person}, else: wait}
  - id: verify
    title: Verify each one let through
    carrier: {capability: research.verify@1}
    forEach: investigate
    inputs: {evidence: item}
    with: {strict: true}
`

func research() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile:      researchReview,
		"steps/rank.star":        "def run(ctx):\n    return ctx[\"inputs\"][\"candidates\"]\n",
		"steps/investigate.star": "def run(ctx):\n    return {\"id\": ctx[\"inputs\"][\"candidate\"][\"id\"]}\n",
	}
}

// A flow says what runs each step, what it repeats over and its gates,
// and reads back as it was written.
func TestAFlowReadsAndRendersItsControl(t *testing.T) {
	b := research()
	d, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	inv := d.Step("investigate")
	if inv.Kind() != flow.RunScript || inv.ForEach != "rank" || inv.Key != "id" || !inv.Asks() || inv.Gates[0].At != flow.BeforeDone {
		t.Fatalf("investigate: %+v", inv)
	}
	ver := d.Step("verify")
	if ver.Kind() != flow.RunCapability || ver.With["strict"] != true || ver.Asks() {
		t.Fatalf("verify: %+v", ver)
	}
	if d.Outputs["verified"] != "verify" || d.Limits["usd"] == nil {
		t.Fatalf("flow: %+v", d)
	}
	again, err := flow.ReadDefinition([]byte(d.Render()))
	if err != nil {
		t.Fatalf("rendered:\n%s\n%v", d.Render(), err)
	}
	if again.Render() != d.Render() {
		t.Fatalf("not stable:\n%s\n---\n%s", d.Render(), again.Render())
	}
	if needs := ver.Needs(); len(needs) != 1 || needs[0] != "investigate" {
		t.Fatalf("verify needs %v", needs)
	}
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	if _, err := b.Program(); err == nil {
		t.Fatal("a flow with gates was made one program")
	}
}

// What a flow says wrong of its control is a problem at its step.
func TestAFlowsControlIsChecked(t *testing.T) {
	cases := []struct{ from, to, want string }{
		{"    carrier: {capability: research.verify@1}\n", "", "says its carrier"},
		{"{capability: research.verify@1}", "{capability: research.verify@1, workflow: other}", "has one carrier"},
		{"forEach: investigate", "forEach: nowhere", "isn't another step"},
		{"key: id", "", ""},
		{"    forEach: rank\n    key: id\n", "", "takes candidate from the item"},
		{"at: before-done", "at: later", "before-start or before-done"},
		{"else: wait}", "else: later}", "wait, skip, fail or ask"},
		{"verified: verify", "verified: input.candidates", "comes from a step"},
		{"limits: {usd: 5, minutes: 60}", "limits: {tokens: 5}", "limits are"},
		{"capability: research.verify@1", "capability: Verify", "is not a capability"},
		{"capability: research.verify@1", "flow: craggy.research/verify@sha256:ab", ""},
		{"capability: research.verify@1", "agent: researcher", "says its goal"},
	}
	for _, c := range cases {
		b := research()
		b[flow.DefinitionFile] = strings.Replace(researchReview, c.from, c.to, 1)
		probs := flow.Validate(b, flow.Env{Values: true})
		got := ""
		for _, p := range probs {
			got += p.Error() + "\n"
		}
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%q -> %q: want %q, got %q", c.from, c.to, c.want, got)
		}
	}
	b := research()
	if probs := flow.Validate(b, flow.Env{Values: true, Runs: []string{flow.RunScript}}); len(probs) != 1 || !strings.Contains(probs[0].Message, "doesn't run") {
		t.Fatalf("a host that runs scripts alone: %v", probs)
	}
}

// pipeline.yaml is upgraded to flow.yaml once; an upgraded bundle is a
// flow and upgrading it again changes nothing.
func TestAPipelineIsUpgradedOnce(t *testing.T) {
	old := flow.Bundle{
		flow.LegacyDefinitionFile: "title: Old\ninputs: {n: {type: number, default: 2}}\nrequires: []\nsteps:\n  - id: a\n    script: steps/a.star\n    inputs: {n: input.n}\n",
		"steps/a.star":            "def run(ctx):\n    return ctx[\"inputs\"][\"n\"]\n",
	}
	if !flow.IsLegacy(old) {
		t.Fatal("pipeline.yaml isn't legacy")
	}
	up, note, err := flow.Upgrade(old)
	if err != nil || note == "" || flow.IsLegacy(up) {
		t.Fatalf("%q %v", note, err)
	}
	if _, ok := up[flow.LegacyDefinitionFile]; ok || up["steps/a.star"] != old["steps/a.star"] {
		t.Fatalf("upgraded: %v", up.Paths())
	}
	again, note, err := flow.Upgrade(up)
	if err != nil || note != "" || again.Digest() != up.Digest() {
		t.Fatalf("again: %q %v", note, err)
	}
	if probs := flow.Validate(up, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
}

// A flow.yaml written before the common form, with no kind and each step's
// carrier beside its other fields, is refused with what to write instead,
// and Upgrade rewrites it once: kind first, each carrier under carrier.
func TestAFlowInTheOldSpellingIsUpgradedOnce(t *testing.T) {
	old := flow.Bundle{
		flow.DefinitionFile: "title: Old\nsteps:\n  - id: a\n    script: steps/a.star\n  - id: b\n    agent: helper\n    goal: Say it.\n    guidance: [Briefly.]\n    after: [a]\n",
		"steps/a.star":      "def run(ctx):\n    return 1\n",
	}
	if _, err := old.Definition(); err == nil || !strings.Contains(err.Error(), "under its carrier") {
		t.Fatalf("read: %v", err)
	}
	if !flow.IsLegacy(old) {
		t.Fatal("the old spelling isn't legacy")
	}
	up, note, err := flow.Upgrade(old)
	if err != nil || note == "" || flow.IsLegacy(up) {
		t.Fatalf("%q %v", note, err)
	}
	d, err := up.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if a, b := d.Step("a"), d.Step("b"); a.Carrier.Script != "steps/a.star" || b.Carrier.Agent != "helper" || b.Carrier.Goal != "Say it." || len(b.Carrier.Guidance) != 1 {
		t.Fatalf("steps: %+v %+v", a, b)
	}
	if !strings.HasPrefix(up[flow.DefinitionFile], "kind: core.flow@1\n") || !strings.Contains(up[flow.DefinitionFile], "carrier: {script: steps/a.star}") {
		t.Fatalf("rendered:\n%s", up[flow.DefinitionFile])
	}
	if again, note, err := flow.Upgrade(up); err != nil || note != "" || again.Digest() != up.Digest() {
		t.Fatalf("again: %q %v", note, err)
	}
	noKind := flow.Bundle{flow.DefinitionFile: "title: x\nsteps: []\n"}
	if _, err := noKind.Definition(); err == nil || !strings.Contains(err.Error(), "kind: core.flow@1") {
		t.Fatalf("no kind: %v", err)
	}
}

// Removing a step takes the outputs it answered with it; renaming one
// follows through what repeats over it and the flow's outputs.
func TestEditsKeepAFlowsWiringWhole(t *testing.T) {
	b := research()
	renamed, _, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "investigate", Set: map[string]json.RawMessage{"id": json.RawMessage(`"inspect"`)}}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := renamed.Definition()
	if d.Step("verify").ForEach != "inspect" {
		t.Fatalf("verify repeats over %q", d.Step("verify").ForEach)
	}
	removed, _, err := flow.Apply(b, []flow.Op{{Op: "remove", ID: "verify"}})
	if err != nil {
		t.Fatal(err)
	}
	if probs := flow.Validate(removed, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("after removing verify: %v", probs)
	}
	if d, _ := removed.Definition(); len(d.Outputs) != 0 {
		t.Fatalf("outputs: %v", d.Outputs)
	}
}

// A flow that works over what the lab holds, as a campaign runs one: a
// station step, an agent's guidance, a step repeating over the rows of a
// table a station made. It reads, checks and writes back the same.
func TestAFlowOverTheLabReadsAndChecks(t *testing.T) {
	b, err := flow.ReadDir("testdata/android-assessment")
	if err != nil {
		t.Fatal(err)
	}
	d, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	so, df := d.Step("shared-objects"), d.Step("dangerous-functions")
	if so.Kind() != flow.RunStation || df.Each == nil || df.Each.Rows != "artifact.table" || df.Each.Key != "path" || df.Kind() != flow.RunAgent {
		t.Fatalf("steps: %+v %+v", so, df)
	}
	if needs := df.Needs(); len(needs) != 1 || needs[0] != "shared-objects" {
		t.Fatalf("needs: %v", needs)
	}
	again, err := flow.ReadDefinition([]byte(d.Render()))
	if err != nil || again.Render() != d.Render() {
		t.Fatalf("not stable: %v\n%s", err, d.Render())
	}
	if len(d.Takes) != 1 || d.Version != 7 || len(d.Step("research").Carrier.Guidance) != 3 {
		t.Fatalf("flow: %+v", d)
	}
}
