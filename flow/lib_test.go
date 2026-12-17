package flow_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	starjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"

	"github.com/craggy-io/agent-sdk/flow"
	"github.com/craggy-io/graph-services/edit"
	"github.com/craggy-io/graph-services/ir"
	"github.com/craggy-io/script-services/dialect"
	"github.com/craggy-io/script-services/values"
)

// called is one call a run made.
type called struct {
	Ref  string
	Args map[string]any
}

// run runs a bundle's run(ctx) over Lib with a call built-in that answers
// with answer, and returns what it called and printed.
func run(t *testing.T, b flow.Bundle, inputs any, answer func(called) any) ([]called, []flow.Event, starlark.Value) {
	t.Helper()
	return runOnce(t, b, inputs, answer)
}

func runOnce(t *testing.T, b flow.Bundle, inputs any, answer func(called) any) ([]called, []flow.Event, starlark.Value) {
	t.Helper()
	calls, events, out, err := runErr(t, b, inputs, answer)
	if err != nil {
		if ee, ok := err.(*starlark.EvalError); ok {
			t.Fatal(ee.Backtrace())
		}
		t.Fatal(err)
	}
	return calls, events, out
}

// runErr is runOnce, answering the error run(ctx) failed with.
func runErr(t *testing.T, b flow.Bundle, inputs any, answer func(called) any) ([]called, []flow.Event, starlark.Value, error) {
	t.Helper()
	program, err := b.Program()
	if err != nil {
		t.Fatal(err)
	}
	var calls []called
	var events []flow.Event
	call := starlark.NewBuiltin("call", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		c := called{Ref: string(args[0].(starlark.String)), Args: map[string]any{}}
		for _, kv := range kwargs {
			raw, err := values.ToJSON(kv[1])
			if err != nil {
				return nil, err
			}
			var v any
			json.Unmarshal(raw, &v)
			c.Args[string(kv[0].(starlark.String))] = v
		}
		calls = append(calls, c)
		raw, _ := json.Marshal(answer(c))
		return starjson.Module.Members["decode"].(*starlark.Builtin).CallInternal(nil, starlark.Tuple{starlark.String(raw)}, nil)
	})
	pre := flow.Builtins()
	pre["call"] = call
	pre["pipeline"] = starlark.NewBuiltin("pipeline", func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
		return starlark.None, nil
	})
	mods := b.Modules()
	loaded := map[string]starlark.StringDict{}
	thread := &starlark.Thread{Print: func(_ *starlark.Thread, msg string) {
		if ev, ok := flow.ReadEvent(msg); ok {
			events = append(events, ev)
		}
	}}
	thread.Load = func(th *starlark.Thread, module string) (starlark.StringDict, error) {
		if g, ok := loaded[module]; ok {
			return g, nil
		}
		src, ok := mods[module]
		if !ok {
			return nil, fmt.Errorf("no module %s", module)
		}
		g, err := starlark.ExecFileOptions(dialect.FileOptions, th, module, src, pre)
		loaded[module] = g
		return g, err
	}
	g, err := starlark.ExecFileOptions(dialect.FileOptions, thread, flow.FileName, program, pre)
	if err != nil {
		t.Fatal(err)
	}
	ctx := starlark.NewDict(2)
	in, _ := json.Marshal(inputs)
	inV, err := starjson.Module.Members["decode"].(*starlark.Builtin).CallInternal(thread, starlark.Tuple{starlark.String(in)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx.SetKey(starlark.String("inputs"), inV)
	files := starlark.NewDict(len(b))
	for p, text := range b.Flow() {
		files.SetKey(starlark.String(p), starlark.String(text))
	}
	ctx.SetKey(starlark.String("files"), files)
	out, err := starlark.Call(thread, g["run"], starlark.Tuple{ctx}, nil)
	return calls, events, out, err
}

func TestACallStepCallsAnyCapability(t *testing.T) {
	b := flow.NewDefinition(flow.Header{
		Title:      "Notes",
		Inputs:     map[string]flow.Input{"posts": {Dataset: "project-zero/posts", Key: "url"}},
		InputOrder: []string{"posts"},
	})
	var each, read, fetch, keep flow.Step
	for raw, s := range map[string]*flow.Step{
		`{"kind":"read","id":"posts","input":"posts"}`:                                                                            &read,
		`{"kind":"for_each","id":"each","over":"posts","item":"post","steps":[]}`:                                                 &each,
		`{"kind":"call","id":"fetch","capability":"artifacts.get@1","args":{"kind":"note"},"bind":{"id":"post.url"},"out":"doc"}`: &fetch,
		`{"kind":"keep_if","id":"big","over":"doc","field":"size","op":">","value":10}`:                                           &keep,
	} {
		if err := json.Unmarshal([]byte(raw), s); err != nil {
			t.Fatal(err)
		}
	}
	b, summary, err := flow.Apply(b, []flow.Op{
		{Op: "add", Step: &read},
		{Op: "add", Step: &each},
		{Op: "add", Step: &fetch, Parent: "each"},
		{Op: "add", Step: &keep},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(summary, "Inserted child posts, inserted child each, added fetch in steps/each.star") {
		t.Fatalf("summary = %q", summary)
	}
	// Wire ports and edges cleanly using graph-services/edit.
	n, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	for cid, ports := range map[string]ir.PortSet{
		"posts": {In: []ir.Port{{Name: "posts", Type: "dataset.rows"}}, Out: []ir.Port{{Name: "out", Type: "dataset.rows"}}},
		"each":  {In: []ir.Port{{Name: "posts", Type: "dataset.rows"}}, Out: []ir.Port{{Name: "doc", Type: "json"}}},
		"big":   {In: []ir.Port{{Name: "doc", Type: "json"}}, Out: []ir.Port{{Name: "out", Type: "json"}}},
	} {
		c := n.Body.Nodes[cid]
		c.Inline.Ports = ports
		n.Body.Nodes[cid] = c
	}
	b[flow.DefinitionFile], err = flow.RenderDefinition(n)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err = flow.ApplyCommands(b, []edit.Command{
		{Op: edit.OpRewire, Edge: &ir.Edge{From: "self.in.posts", To: "posts.in.posts"}},
		{Op: edit.OpRewire, Edge: &ir.Edge{From: "posts.out.out", To: "each.in.posts"}},
		{Op: edit.OpRewire, Edge: &ir.Edge{From: "each.out.doc", To: "big.in.doc"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	n, err = b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(n.Requires, []string{"artifacts.get@1"}) {
		t.Fatalf("requires = %v", n.Requires)
	}
	if want := `flow.call(id = "fetch", capability = "artifacts.get@1", args = {"kind": "note"}, bind = {"id": "post.url"}, out = "doc")`; !strings.Contains(b["steps/each.star"], want) {
		t.Fatalf("no %s in: %s", want, b["steps/each.star"])
	}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}

	inputs := map[string][]map[string]any{"posts": flow.Keyed([]map[string]any{{"url": "a"}, {"url": "b"}}, "url")}
	calls, events, out := run(t, b, inputs, func(c called) any {
		return map[string]any{"id": c.Args["id"], "size": map[string]int{"a": 5, "b": 50}[c.Args["id"].(string)]}
	})
	want := []called{
		{Ref: "artifacts.get@1", Args: map[string]any{"kind": "note", "id": "a"}},
		{Ref: "artifacts.get@1", Args: map[string]any{"kind": "note", "id": "b"}},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %+v", calls)
	}
	if got := out.(*starlark.Dict); got.String() != `{"posts": 2, "each": 1, "big": 1}` {
		t.Fatalf("run returned %s", got)
	}
	var done []string
	for _, ev := range events {
		if ev.Done != "" {
			done = append(done, fmt.Sprintf("%s=%d", ev.Done, ev.Count))
		}
	}
	if strings.Join(done, " ") != "posts=2 fetch=2 each=2 big=1" {
		t.Fatalf("done events = %v", done)
	}
}

func TestACallStepIsChecked(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Bad
requires: [artifacts.get@1]
body:
  kind: graph
  nodes:
    a:
      node:
        kind: graph.node@1
        title: A
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/a.star}
    b:
      node:
        kind: graph.node@1
        title: B
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/b.star}
`,
		"steps/a.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.call(id = "a", capability = "not a ref", out = "x"))
`,
		"steps/b.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.call(id = "b", capability = "artifacts.get@1", bind = {"id": "nothing.id"}))
`,
	}
	probs := flow.Validate(b, flow.Env{})
	var msgs []string
	for _, p := range probs {
		msgs = append(msgs, p.Error())
	}
	got := strings.Join(msgs, "\n")
	for _, want := range []string{`step a: "not a ref" isn't a capability reference`, `step b: binds id to "nothing.id", which no earlier step makes`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}

func TestReads(t *testing.T) {
	scripts := []string{
		`def run(ctx): return flow.step(ctx, flow.save(id = "s", path = "skills/{skill.slug}/{lang}.md", text = "text"))`,
		`def run(ctx): return flow.step(ctx, flow.call(id = "c", capability = "a.b@1", bind = {"y": "post.url", "x": "doc"}, out = "z"))`,
		`def run(ctx): return flow.step(ctx, flow.ask(id = "a", prompt = "p.md", input = "post", out = "answer"))`,
	}
	var got []string
	for i, src := range scripts {
		s, ok := flow.ScriptStep(fmt.Sprintf("steps/s%d.star", i), src)
		if !ok {
			t.Fatalf("script %d did not parse as flow step", i)
		}
		got = append(got, strings.Join(s.Reads(), ","))
	}
	if strings.Join(got, " ") != "skill,lang,text doc,post post" {
		t.Fatalf("reads = %v", got)
	}
}

func TestSourceOnly(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Source only
ports:
  in: [{name: post, type: json}]
requires: [core.models.complete@1]
body:
  kind: graph
  nodes:
    write:
      node:
        kind: graph.node@1
        title: Write
        ports:
          in: [{name: post, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/write.star}
  edges:
    - {from: self.in.post, to: write.in.post}
`,
		"steps/write.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.ask(id = "write", prompt = "prompts/write.md", input = "post", out = "text"))
`,
	}
	if probs := flow.Validate(b, flow.Env{SourceOnly: true, Values: true}); len(probs) > 0 {
		t.Fatalf("source only: %v", probs)
	}
	if probs := flow.Validate(b, flow.Env{Values: true}); len(probs) == 0 {
		t.Fatal("the missing prompt went unseen")
	}
}

func TestReadEvent(t *testing.T) {
	ev, ok := flow.ReadEvent(`flow:{"step":"find","item":2,"keys":["a"]}`)
	if !ok || ev.Step != "find" || *ev.Item != 2 || ev.Keys[0] != "a" {
		t.Fatalf("%+v %v", ev, ok)
	}
	if _, ok := flow.ReadEvent("hello"); ok {
		t.Fatal("a plain print is not an event")
	}
}

// An answer cut off at max_tokens, or one that isn't JSON, fails its step
// saying so, rather than with the JSON decoder's offset.
func TestAskSaysWhyItsAnswerIsNotJSON(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Extract
ports:
  in: [{name: post, type: json}]
requires: [core.models.complete@1]
body:
  kind: graph
  nodes:
    extract:
      node:
        kind: graph.node@1
        title: Extract
        ports:
          in: [{name: post, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/extract.star}
  edges:
    - {from: self.in.post, to: extract.in.post}
`,
		"steps/extract.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.ask(id = "extract", prompt = "prompts/extract.md", input = "post", out = "answer", schema = "schemas/extract.json", max_tokens = 300))
`,
		"prompts/extract.md":   "Extract.",
		"schemas/extract.json": `{"type": "object", "properties": {"summary": {"type": "string"}}}`,
	}
	for _, c := range []struct{ finish, text, want string }{
		{"length", `{"summary": "a long`, "cut off at max_tokens (300)"},
		{"stop", `not json at all`, "the model's answer is not JSON: not json at all"},
	} {
		_, _, _, err := runErr(t, b, map[string]any{"post": "a post"}, func(called) any {
			return map[string]any{"text": c.text, "finish": c.finish}
		})
		if err == nil || !strings.Contains(err.Error(), "step extract: ") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.finish, err)
		}
	}
}
