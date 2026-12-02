package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.starlark.net/starlark"

	"github.com/craggy-io/agent-sdk/flow"
)

// evidence is a two-step pipeline written as a definition: the summary is
// listed first, but it takes the collection's output, so it runs second.
func evidence() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Evidence review
inputs:
  component: {type: text, label: Component, default: HTTP parser}
requires: [core.packs.write@1]
steps:
  - id: summarize
    title: Summarize evidence
    carrier: {script: steps/summarize.star}
    inputs:
      evidence: collect
      where: collect.component
  - id: collect
    title: Collect evidence
    carrier: {script: steps/collect.star}
    inputs:
      component: input.component
`,
		"steps/collect.star": `def run(ctx):
    c = ctx["inputs"]["component"]
    return {"component": c, "notes": ["parses " + c, "cites RFC 9110"]}
`,
		"steps/summarize.star": `def run(ctx):
    notes = ctx["inputs"]["evidence"]["notes"]
    text = ctx["inputs"]["where"] + ": " + "; ".join(notes)
    call("core.packs.write@1", path = "summary.txt", text = text)
    return text
`,
	}
}

// The runner runs what the definition declares: each step after the steps
// whose output it takes, each script given exactly what its step takes.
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
	b[flow.DefinitionFile] += "  - id: first\n    carrier: {script: steps/first.star}\n"
	b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], "    inputs:\n      component: input.component\n", "    inputs:\n      component: input.component\n    after: [first]\n", 1)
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

// A definition reads back as it was written, and writes canonically.
func TestADefinitionReadsAndWritesBack(t *testing.T) {
	d, err := evidence().Definition()
	if err != nil {
		t.Fatal(err)
	}
	if d.Title != "Evidence review" || len(d.Steps) != 2 || d.Steps[0].InputOrder[1] != "where" || d.Inputs["component"].Default != "HTTP parser" {
		t.Fatalf("read %+v", d)
	}
	again, err := flow.ReadDefinition([]byte(d.Render()))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d, again) {
		t.Fatalf("written back differently:\n%s", d.Render())
	}
	// Every kind of input writes back as it reads, a dataset's limit and
	// params among them.
	d.Inputs["cves"] = flow.Input{Dataset: "nvd/cves", Key: "id", Where: "score > 7", Params: map[string]any{"since": "2020"}, Limit: 25}
	d.InputOrder = append(d.InputOrder, "cves")
	again, err = flow.ReadDefinition([]byte(d.Render()))
	if err != nil || !reflect.DeepEqual(again.Inputs["cves"], d.Inputs["cves"]) {
		t.Fatalf("dataset input written back as %+v (%v): %s", again, err, d.Render())
	}
	if _, err := flow.ReadDefinition([]byte("title: x\nstep: []\n")); err == nil || !strings.Contains(err.Error(), `no field "step"`) {
		t.Fatalf("a misspelt field: %v", err)
	}
}

// Changing the order or the wiring changes pipeline.yaml alone; changing
// how a step works changes its script alone.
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
	wired, summary, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "summarize", Set: set("inputs", `{"evidence": "collect", "where": "input.component"}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if got := changed(b, wired); !reflect.DeepEqual(got, []string{flow.DefinitionFile}) || !strings.Contains(wired[flow.DefinitionFile], "where: input.component") {
		t.Fatalf("rewiring changed %v (%s):\n%s", got, summary, wired[flow.DefinitionFile])
	}
	moved, _, err := flow.Apply(b, []flow.Op{{Op: "move", ID: "collect"}})
	if err != nil {
		t.Fatal(err)
	}
	d, _ := moved.Definition()
	if got := changed(b, moved); !reflect.DeepEqual(got, []string{flow.DefinitionFile}) || d.Steps[0].ID != "collect" {
		t.Fatalf("moving changed %v", got)
	}
	text := strings.Replace(b["steps/summarize.star"], `"; "`, `" | "`, 1)
	rescripted, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: "steps/summarize.star", Text: &text}})
	if err != nil {
		t.Fatal(err)
	}
	if got := changed(b, rescripted); !reflect.DeepEqual(got, []string{"steps/summarize.star"}) {
		t.Fatalf("a script edit changed %v", got)
	}
	// A rename follows the steps that take it.
	renamed, _, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "collect", Set: set("id", `"gather"`)}})
	if err != nil {
		t.Fatal(err)
	}
	if d, _ := renamed.Definition(); d.Step("summarize").Inputs["where"] != "gather.component" || d.Step("gather") == nil {
		t.Fatalf("rename:\n%s", renamed[flow.DefinitionFile])
	}
	// A step added by definition starts with a script of its own.
	added, _, err := flow.Apply(b, []flow.Op{{Op: "add", After: "collect", Def: &flow.StepDef{ID: "publish", Title: "Publish", Inputs: map[string]string{"summary": "summarize"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(added["steps/publish.star"], `summary = ctx["inputs"]["summary"]`) {
		t.Fatalf("template:\n%s", added["steps/publish.star"])
	}
	if probs := flow.Validate(added, flow.Env{Values: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	removed, _, err := flow.Apply(added, []flow.Op{{Op: "remove", ID: "publish"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := removed["steps/publish.star"]; ok {
		t.Fatal("remove left the script")
	}
	// pipeline.yaml written as source is checked, and kept as written.
	bad := "title: x\nsteps: [{id: a}]\nnope: 1\n"
	if _, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: flow.DefinitionFile, Text: &bad}}); err == nil {
		t.Fatal("a broken pipeline.yaml was taken")
	}
	good := "# kept\n" + b[flow.DefinitionFile]
	src, _, err := flow.Apply(b, []flow.Op{{Op: "file", Path: flow.DefinitionFile, Text: &good}})
	if err != nil || src[flow.DefinitionFile] != good {
		t.Fatalf("source edit: %v", err)
	}
	// A step written into the source starts with a script from the template.
	grown := good + "  - id: publish\n    carrier: {script: steps/publish.star}\n    inputs: {summary: summarize}\n"
	src, summary, err = flow.Apply(b, []flow.Op{{Op: "file", Path: flow.DefinitionFile, Text: &grown}})
	if err != nil || !strings.Contains(src["steps/publish.star"], `summary = ctx["inputs"]["summary"]`) || summary != "Rewrote flow.yaml, wrote steps/publish.star" {
		t.Fatalf("source with a new step: %q, %v", summary, err)
	}
}

// What is wrong with a definition is a problem at the step it is in.
func TestADefinitionIsChecked(t *testing.T) {
	cases := []struct{ file, from, to, want string }{
		{flow.DefinitionFile, "evidence: collect", "evidence: nothing", "takes evidence from nothing, which isn't a step"},
		{flow.DefinitionFile, "component: input.component", "component: input.missing", "takes component from input missing"},
		{flow.DefinitionFile, "      where: collect.component\n", "      where: collect.component\n    after: [summarize]\n", "isn't another step"},
		{flow.DefinitionFile, "    inputs:\n      component: input.component\n", "    after: [summarize]\n", "need each other in a cycle"},
		{flow.DefinitionFile, "script: steps/collect.star", "script: steps/gone.star", "its script steps/gone.star doesn't exist"},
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

// A legacy pipeline is translated with one script per step: a Code step's
// function moves to lib/code.star, the step takes every variable before it
// as the function was handed them, and an edit then changes only the
// definition. The original bundle is untouched.
func TestALegacyPipelineIsTranslated(t *testing.T) {
	b := flow.Bundle{flow.FileName: handWritten}
	tr := flow.Translate(b)
	if !tr.Translated || tr.Steps != 2 {
		t.Fatalf("translation: %+v", tr)
	}
	out := tr.Bundle
	if _, ok := out[flow.FileName]; ok || b[flow.FileName] != handWritten {
		t.Fatal("pipeline.star kept, or the original changed")
	}
	code := out[flow.CodeFile]
	if !strings.Contains(code, "def titles(env):\n    return [p[\"title\"].upper() for p in env[\"posts\"]]\n") || !strings.Contains(code, "# A helper the flow can't express: kept as it is.") || strings.Contains(code, "STEPS") || strings.Contains(code, "pipeline(") {
		t.Fatalf("lib/code.star:\n%s", code)
	}
	if want := "load(\"lib/code.star\", \"titles\")\n\ndef run(ctx):\n    return flow.step(ctx, flow.code(id = \"titles\", fn = titles, out = \"titles\"))\n"; !strings.Contains(out["steps/titles.star"], want) {
		t.Fatalf("steps/titles.star:\n%s", out["steps/titles.star"])
	}
	d, _ := out.Definition()
	if d.Step("titles").Inputs["posts"] != "posts" || d.Step("posts").Inputs["posts"] != "input.posts" {
		t.Fatalf("wiring:\n%s", out[flow.DefinitionFile])
	}
	if probs := flow.Validate(out, flow.Env{}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	edited, summary, err := flow.Apply(b, []flow.Op{{Op: "edit", ID: "posts", Set: map[string]json.RawMessage{"title": json.RawMessage(`"The posts"`)}}})
	if err != nil {
		t.Fatal(err)
	}
	if summary != "Pipeline.star became flow.yaml with 2 steps, changed the title of The posts" || edited["steps/titles.star"] != out["steps/titles.star"] {
		t.Fatalf("summary %q", summary)
	}
	// The reference pipeline: For each steps keep their flow steps, and an
	// argument of one inside a loop is edited in its script.
	ref := references(t)["project-zero-skills"]
	next, _, err := flow.Apply(ref, []flow.Op{{Op: "edit", ID: "confident", Set: map[string]json.RawMessage{"value": json.RawMessage(`0.8`)}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(next["steps/each_post.star"], `op = ">=", value = 0.8)`) {
		t.Fatalf("steps/each_post.star:\n%s", next["steps/each_post.star"])
	}
	nd, _ := next.Definition()
	if nd.Step("by_technique").Inputs["techniques"] != "each_post.techniques" || nd.Step("each_skill").Inputs["skills"] != "by_technique" {
		t.Fatalf("wiring:\n%s", next[flow.DefinitionFile])
	}
	if probs := flow.Validate(next, env()); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
}

// A pipeline whose Starlark the definition can't hold faithfully isn't
// translated: Translate keeps it as it was and says why, and Upgrade
// keeps the whole program as the script of a flow's one step.
func TestUntranslatablePipelinesAreKept(t *testing.T) {
	cases := map[string]string{
		"hand-written run": `load("@craggy/flow.star", "flow")
pipeline(title = "Own", inputs = {}, requires = [])
def run(ctx):
    return {"n": 1}
`,
		"run does more":        strings.Replace(handWritten, "    return flow.run(ctx, STEPS)", "    out = flow.run(ctx, STEPS)\n    return out", 1),
		"STEPS used elsewhere": handWritten + "\nCOUNT = len(STEPS)\n",
		"mutating code": strings.Replace(handWritten, `    return [p["title"].upper() for p in env["posts"]]`, `    env["seen"] = True
    return []`, 1),
	}
	for name, src := range cases {
		b := flow.Bundle{flow.FileName: src}
		tr := flow.Translate(b)
		if tr.Translated || tr.Reason == "" || tr.Bundle[flow.FileName] != src || len(tr.Bundle) != 1 {
			t.Errorf("%s: %+v", name, tr)
		}
		up, note, err := flow.Upgrade(b)
		if err != nil || up[flow.ProgramScript] != src || !strings.Contains(note, "runs whole") {
			t.Errorf("%s: upgraded: %q %v", name, note, err)
		}
		d, err := up.Definition()
		if err != nil || len(d.Steps) != 1 || d.Steps[0].Carrier.Script != flow.ProgramScript || d.Outputs["result"] != "program" {
			t.Errorf("%s: the upgraded flow: %v", name, err)
		}
		if _, ok := up[flow.FileName]; ok || flow.IsLegacy(up) {
			t.Errorf("%s: the legacy program is still a pipeline", name)
		}
		if p, err := b.Program(); err != nil || p != src {
			t.Errorf("%s: the program isn't the original", name)
		}
	}
}

// A program made from a definition is never stored: it is pipeline.yaml's
// steps in order with their scripts loaded.
func TestTheProgramIsMadeFromTheDefinition(t *testing.T) {
	b := evidence()
	p, err := b.Program()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`load("steps/collect.star", _step_0 = "run")`,
		`load("steps/summarize.star", _step_1 = "run")`,
		`{"id": "summarize", "title": "Summarize evidence", "inputs": [["evidence", "collect"], ["where", "collect.component"]]}`,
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
