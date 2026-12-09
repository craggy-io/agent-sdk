package flow_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

func TestNestedForEachGathersOutputsAndLineage(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Nested
ports:
  in: [{name: posts, type: dataset.rows}]
requires: [notes.get@1]
meta:
  inputs:
    posts: {dataset: posts, key: id}
body:
  kind: graph
  nodes:
    outer:
      node:
        kind: graph.node@1
        title: Outer loop
        ports:
          in: [{name: posts, type: dataset.rows}]
          out: [{name: found, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/outer.star}
    sort:
      node:
        kind: graph.node@1
        title: Sort found
        ports:
          in: [{name: found, type: json}]
          out: [{name: out, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/sort.star}
  edges:
    - {from: self.in.posts, to: outer.in.posts}
    - {from: outer.out.found, to: sort.in.found}
`,
		"steps/outer.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.for_each(id = "outer", over = "posts", item = "post", steps = [
        flow.for_each(id = "inner", over = "post.groups", item = "group", steps = [
            flow.call(id = "fetch", capability = "notes.get@1", bind = {"id": "group.id"}, out = "found"),
        ]),
    ]))
`,
		"steps/sort.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.sort(id = "sort", over = "found", by = "id"))
`,
	}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) != 0 {
		t.Fatalf("validation: %v", probs)
	}
	inputs := map[string]any{"posts": flow.Keyed([]map[string]any{
		{"id": "p1", "groups": []map[string]any{{"id": "a", "_key": "g1"}, {"id": "b", "_key": "g2"}}},
		{"id": "p2", "groups": []map[string]any{}},
		{"id": "p3", "groups": []map[string]any{{"id": "c", "_key": "g3"}}},
	}, "id")}
	calls, events, out := run(t, b, inputs, func(c called) any {
		return map[string]any{"id": c.Args["id"]}
	})
	if len(calls) != 3 || calls[0].Args["id"] != "a" || calls[1].Args["id"] != "b" || calls[2].Args["id"] != "c" {
		t.Fatalf("calls = %+v", calls)
	}
	if got := out.String(); got != `{"outer": 1, "sort": 3}` {
		t.Fatalf("output = %s", got)
	}
	var paths [][]int
	var keys [][]string
	done := map[string]int{}
	for _, ev := range events {
		if ev.Step == "fetch" {
			paths = append(paths, ev.Items)
			keys = append(keys, ev.Keys)
		}
		if ev.Done != "" {
			done[ev.Done] = ev.Count
		}
	}
	if !reflect.DeepEqual(paths, [][]int{{0, 0}, {0, 1}, {2, 0}}) {
		t.Fatalf("nested paths = %v", paths)
	}
	if !reflect.DeepEqual(keys, [][]string{{"p1", "g1"}, {"p1", "g2"}, {"p3", "g3"}}) {
		t.Fatalf("nested keys = %v", keys)
	}
	if done["outer"] != 3 || done["inner"] != 3 || done["fetch"] != 3 || done["sort"] != 3 {
		t.Fatalf("done counts = %v", done)
	}
}

func TestNestedForEachKeepsItemsScopedAndRestrictions(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Nested
ports:
  in: [{name: rows, type: json}]
body:
  kind: graph
  nodes:
    outer:
      node:
        kind: graph.node@1
        title: Outer
        ports:
          in: [{name: rows, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/outer.star}
    bad:
      node:
        kind: graph.node@1
        title: Bad
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/bad.star}
  edges:
    - {from: self.in.rows, to: outer.in.rows}
`,
		"steps/outer.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.for_each(id = "outer", over = "rows", item = "row", steps = [
        flow.for_each(id = "inner", over = "row.parts", item = "part", steps = [
            flow.dataset(id = "save", over = "part", collection = "parts"),
        ]),
    ]))
`,
		"steps/bad.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.sort(id = "bad", over = "part", by = "id"))
`,
	}
	got := problems(flow.Validate(b, flow.Env{Values: true}))
	for _, want := range []string{"step save: save as dataset outside a For each", "step bad: reads part, which its node doesn't take"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestThreeLevelsOfForEach(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Three levels
ports:
  in: [{name: rows, type: dataset.rows}]
requires: [notes.get@1]
meta:
  inputs:
    rows: {dataset: rows, key: id}
body:
  kind: graph
  nodes:
    outer:
      node:
        kind: graph.node@1
        title: Outer
        ports:
          in: [{name: rows, type: dataset.rows}]
          out: [{name: found, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/outer.star}
  edges:
    - {from: self.in.rows, to: outer.in.rows}
`,
		"steps/outer.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.for_each(id = "outer", over = "rows", item = "row", steps = [
        flow.for_each(id = "middle", over = "row.groups", item = "group", steps = [
            flow.for_each(id = "inner", over = "group.notes", item = "note", steps = [
                flow.call(id = "fetch", capability = "notes.get@1", bind = {"id": "note.id"}, out = "found"),
            ]),
        ]),
    ]))
`,
	}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) != 0 {
		t.Fatalf("validation: %v", probs)
	}
	inputs := map[string]any{"rows": flow.Keyed([]map[string]any{{"id": "r", "groups": []map[string]any{{"notes": []map[string]any{{"id": "n"}}}}}}, "id")}
	_, events, out := run(t, b, inputs, func(c called) any { return map[string]any{"id": c.Args["id"]} })
	if out.String() != `{"outer": 1}` {
		t.Fatalf("output = %s", out)
	}
	for _, ev := range events {
		if ev.Step == "fetch" {
			if !reflect.DeepEqual(ev.Items, []int{0, 0, 0}) || ev.Item == nil || *ev.Item != 0 || !reflect.DeepEqual(ev.Keys, []string{"r"}) {
				t.Fatalf("deep event = %+v", ev)
			}
			return
		}
	}
	t.Fatal("no deep step event")
}
