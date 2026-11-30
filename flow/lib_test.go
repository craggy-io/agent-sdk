package flow_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	starjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"

	"github.com/craggy-io/agent-sdk/flow"
	"github.com/craggy-io/script-services/dialect"
	"github.com/craggy-io/script-services/values"
)

// called is one call a run made.
type called struct {
	Ref  string
	Args map[string]any
}

// run runs a bundle's run(ctx) over Lib with a call built-in that answers
// with answer, and returns what it called and printed. A legacy bundle is
// also translated (flow.Translate) and run again, and the translation must
// make the same calls and print the same progress: the migration is held
// to every pipeline these tests run.
func run(t *testing.T, b flow.Bundle, inputs any, answer func(called) any) ([]called, []flow.Event, starlark.Value) {
	t.Helper()
	calls, events, out := runOnce(t, b, inputs, answer)
	if !b.IsDefinition() {
		tr := flow.Translate(b)
		if !tr.Translated {
			t.Fatalf("not translated: %s", tr.Reason)
		}
		if probs := flow.Validate(tr.Bundle, flow.Env{Values: true}); len(probs) > 0 && len(flow.Validate(b, flow.Env{Values: true})) == 0 {
			t.Fatalf("the translation has problems the original hasn't: %v", probs)
		}
		tcalls, tevents, _ := runOnce(t, tr.Bundle, inputs, answer)
		if !reflect.DeepEqual(calls, tcalls) {
			t.Fatalf("the translation calls %+v, not %+v", tcalls, calls)
		}
		if !reflect.DeepEqual(events, tevents) {
			t.Fatalf("the translation prints %+v, not %+v", tevents, events)
		}
	}
	return calls, events, out
}

func runOnce(t *testing.T, b flow.Bundle, inputs any, answer func(called) any) ([]called, []flow.Event, starlark.Value) {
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
	pre := starlark.StringDict{
		"call":   call,
		"struct": starlark.NewBuiltin("struct", starlarkstruct.Make),
		"json":   starjson.Module,
		"pipeline": starlark.NewBuiltin("pipeline", func(*starlark.Thread, *starlark.Builtin, starlark.Tuple, []starlark.Tuple) (starlark.Value, error) {
			return starlark.None, nil
		}),
	}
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
	if err != nil {
		if ee, ok := err.(*starlark.EvalError); ok {
			t.Fatal(ee.Backtrace())
		}
		t.Fatal(err)
	}
	return calls, events, out
}

// A call step calls the capability it names with its fixed arguments and
// those it binds to earlier steps, once per item inside a For each. Added
// to a definition by kind, each flow step is a step whose script runs it,
// wired to the steps that make what it reads, and what the scripts call
// joins requires.
func TestACallStepCallsAnyCapability(t *testing.T) {
	b := flow.NewDefinition(flow.Header{Title: "Notes", Inputs: map[string]flow.Input{"posts": {Dataset: "project-zero/posts", Key: "url"}}, InputOrder: []string{"posts"}})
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
		{Op: "add", Step: &each, After: "posts"},
		{Op: "add", Step: &fetch, Parent: "each"},
		{Op: "add", Step: &keep, After: "each"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(summary, "Added posts, added each, added fetch in steps/each.star") {
		t.Fatalf("summary = %q", summary)
	}
	d, err := b.Definition()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Requires, []string{"artifacts.get@1"}) {
		t.Fatalf("requires = %v", d.Requires)
	}
	wiring := map[string]map[string]string{}
	for _, s := range d.Steps {
		wiring[s.ID] = s.Inputs
	}
	if want := map[string]map[string]string{"posts": {"posts": "input.posts"}, "each": {"posts": "posts"}, "big": {"doc": "each.doc"}}; !reflect.DeepEqual(wiring, want) {
		t.Fatalf("wiring = %v", wiring)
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

// A call step that binds a variable no step makes, or names no capability,
// is a problem.
func TestACallStepIsChecked(t *testing.T) {
	src := strings.Replace(legacy(flow.Header{Title: "Bad", Requires: []string{"artifacts.get@1"}}), "STEPS = []",
		`STEPS = [
    flow.call(id = "a", capability = "not a ref", out = "x"),
    flow.call(id = "b", capability = "artifacts.get@1", bind = {"id": "nothing.id"}),
]`, 1)
	probs := flow.Validate(flow.Bundle{flow.FileName: src}, flow.Env{})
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
	fl, err := flow.ReadFlow([]byte(`STEPS = [
    flow.save(id = "s", path = "skills/{skill.slug}/{lang}.md", text = "text"),
    flow.call(id = "c", capability = "a.b@1", bind = {"y": "post.url", "x": "doc"}, out = "z"),
    flow.ask(id = "a", prompt = "p.md", input = "post", out = "answer"),
]
`))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range fl.Steps {
		got = append(got, strings.Join(s.Reads(), ","))
	}
	if strings.Join(got, " ") != "skill,lang,text doc,post post" {
		t.Fatalf("reads = %v", got)
	}
}

// An editor holding only pipeline.star checks it without the files its
// steps name.
func TestSourceOnly(t *testing.T) {
	b, err := flow.ReadDir("testdata/project-zero-skills")
	if err != nil {
		t.Fatal(err)
	}
	only := flow.Bundle{flow.FileName: b[flow.FileName]}
	if probs := flow.Validate(only, flow.Env{SourceOnly: true}); len(probs) > 0 {
		t.Fatalf("source only: %v", probs)
	}
	if probs := flow.Validate(only, flow.Env{}); len(probs) == 0 {
		t.Fatal("the missing prompts went unseen")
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
