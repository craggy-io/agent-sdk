package flow_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

func reviewsBundle() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Reviews
ports:
  in: [{name: reviews, type: dataset.rows}]
requires: [core.models.decide@1]
meta:
  inputs:
    reviews: {dataset: shop.reviews, key: id}
body:
  kind: graph
  nodes:
    each:
      node:
        kind: graph.node@1
        title: Review each
        ports:
          in: [{name: reviews, type: dataset.rows}]
          out: [{name: team, type: json}, {name: stars, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/each.star}
  edges:
    - {from: self.in.reviews, to: each.in.reviews}
`,
		"steps/each.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.for_each(id = "each", over = "reviews", item = "review", steps = [
        flow.decide(id = "team", question = "Which team should answer {review.id}?", input = "review", out = "team", decision = "choice", options = "billing, support", explain = True),
        flow.decide(id = "stars", question = "How happy is the customer?", input = "review", out = "stars", decision = "score", min = 1, max = 5),
    ]))
`,
	}
}

func TestDecideStep(t *testing.T) {
	b := reviewsBundle()
	if probs := flow.Validate(b, flow.Env{SourceOnly: true}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	inputs := map[string]any{"reviews": []any{map[string]any{"id": "r1", "text": "I was charged twice", "_keys": []any{"r1"}}}}
	calls, _, _ := run(t, b, inputs, func(c called) any {
		if c.Args["kind"] == "score" {
			return map[string]any{"value": 2, "confidence": 0.6}
		}
		return map[string]any{"value": "billing", "confidence": 0.9, "reason": "a charge"}
	})
	if len(calls) != 2 || calls[0].Ref != "core.models.decide@1" {
		t.Fatalf("calls %+v", calls)
	}
	team := calls[0].Args
	if team["question"] != "Which team should answer r1?" || team["explain"] != true ||
		!reflect.DeepEqual(team["options"], []any{map[string]any{"value": "billing"}, map[string]any{"value": "support"}}) ||
		!strings.Contains(team["context"].(string), "charged twice") {
		t.Fatalf("team asked %v", team)
	}
	if stars := calls[1].Args; stars["min"] != float64(1) || stars["max"] != float64(5) || stars["options"] != nil {
		t.Fatalf("stars asked %v", stars)
	}
}

func TestDecideStepProblems(t *testing.T) {
	b := flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Bad
ports:
  in: [{name: doc, type: text}]
requires: [core.models.decide@1]
body:
  kind: graph
  nodes:
    a:
      node:
        kind: graph.node@1
        title: A
        ports: {in: [{name: doc, type: text}]}
        body: {kind: leaf, carrier: {kind: script, ref: steps/a.star}}
    b:
      node:
        kind: graph.node@1
        title: B
        ports: {in: [{name: doc, type: text}]}
        body: {kind: leaf, carrier: {kind: script, ref: steps/b.star}}
    c:
      node:
        kind: graph.node@1
        title: C
        ports: {in: [{name: doc, type: text}]}
        body: {kind: leaf, carrier: {kind: script, ref: steps/c.star}}
    d:
      node:
        kind: graph.node@1
        title: D
        ports: {in: [{name: doc, type: text}]}
        body: {kind: leaf, carrier: {kind: script, ref: steps/d.star}}
  edges:
    - {from: self.in.doc, to: a.in.doc}
    - {from: self.in.doc, to: b.in.doc}
    - {from: self.in.doc, to: c.in.doc}
    - {from: self.in.doc, to: d.in.doc}
`,
		"steps/a.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.decide(id = "a", question = "Which?", input = "doc", out = "a", decision = "choice", options = "one"))
`,
		"steps/b.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.decide(id = "b", question = "Spam?", input = "doc", out = "b", options = "x, y"))
`,
		"steps/c.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.decide(id = "c", question = "How much?", input = "doc", out = "c", decision = "score", min = 5, max = 1))
`,
		"steps/d.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.decide(id = "d", question = "Which?", input = "doc", out = "d", decision = "guess"))
`,
	}
	got := problems(flow.Validate(b, flow.Env{SourceOnly: true, Values: true}))
	for _, want := range []string{"step a: a choice decision needs at least two options", "step b: a bool decision takes no options",
		"step c: the lowest score 5 isn't below the highest 1", `step d: decision is "guess"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in:\n%s", want, got)
		}
	}
}
