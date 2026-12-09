package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

// references are the pipelines under testdata, by folder name.
func references(t *testing.T) map[string]flow.Bundle {
	t.Helper()
	b, err := flow.ReadDir("testdata/project-zero-skills")
	if err != nil {
		t.Fatal(err)
	}
	return map[string]flow.Bundle{"project-zero-skills": b}
}

// Every reference pipeline opens as a flow and is written back byte for byte
// when nothing was edited.
func TestReferencePipelinesRoundTripByteForByte(t *testing.T) {
	for name, b := range references(t) {
		src := []byte(b[flow.FileName])
		fl, err := flow.ReadFlow(src)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !fl.HasSteps() || len(fl.Steps) == 0 {
			t.Fatalf("%s: no steps", name)
		}
		if fl.Steps[0].Line != 11 || fl.Steps[1].Steps()[0].Line != 17 {
			t.Fatalf("%s: lines %d, %d", name, fl.Steps[0].Line, fl.Steps[1].Steps()[0].Line)
		}
		if got := string(fl.Source(fl.Steps)); got != string(src) {
			t.Fatalf("%s: written back differently:\n%s", name, got)
		}
		// Through JSON, as the UI sends a flow back.
		data, err := json.Marshal(fl.Steps)
		if err != nil {
			t.Fatal(err)
		}
		var back []*flow.Step
		if err := json.Unmarshal(data, &back); err != nil {
			t.Fatal(err)
		}
		if got := string(fl.Source(back)); got != string(src) {
			t.Fatalf("%s: a flow sent back through JSON was written differently:\n%s", name, got)
		}
	}
}

func env() flow.Env {
	served := map[string]bool{"core.models.complete@1": true, "core.workflows.run@1": true, "core.packs.write@1": true, "core.models.embed@1": true}
	return flow.Env{
		Host:   "the test host",
		Forbid: []string{"studio."},
		Served: func(r string) bool { return served[r] },
		Model: func(id string) (int, bool) {
			switch id {
			case "low":
				return 16000, true
			case "med":
				return 32000, true
			}
			return 0, false
		},
		Dataset: func(n string) bool { return n == "project-zero/posts" || n == "nvd/cves" },
	}
}

func canonicalSkillsFlow() flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Project Zero exploitation skills
ports:
  in:
    - name: posts
      type: dataset.rows
requires: [core.workflows.run@1, core.models.complete@1, core.packs.write@1]
meta:
  inputs:
    posts:
      dataset: project-zero/posts
      key: url
body:
  kind: graph
  nodes:
    find:
      node:
        kind: graph.node@1
        title: Find techniques
        ports:
          in: [{name: post, type: dataset.rows}]
          out: [{name: techniques, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/find.star}
    write:
      node:
        kind: graph.node@1
        title: Write SKILL.md
        ports:
          in: [{name: techniques, type: json}]
          out: [{name: text, type: text}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/write.star}
  edges:
    - {from: self.in.posts, to: find.in.post}
    - {from: find.out.techniques, to: write.in.techniques}
`,
		"steps/find.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.agent(id = "find", prompt = "prompts/find.md", input = "post", out = "techniques", schema = "schemas/find.json", many = True))
`,
		"steps/write.star": `load("@craggy/flow.star", "flow")
def run(ctx):
    return flow.step(ctx, flow.ask(id = "write", prompt = "prompts/write.md", input = "techniques", out = "text", model = "med", max_tokens = 3000))
`,
		"prompts/find.md":   "Find techniques.",
		"prompts/write.md":  "Write skill.",
		"schemas/find.json": `{"type": "object"}`,
	}
}

func TestReferencePipelinesValidate(t *testing.T) {
	if probs := flow.Validate(canonicalSkillsFlow(), env()); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
}

func TestValidationRefuses(t *testing.T) {
	base := canonicalSkillsFlow()
	cases := map[string]func(flow.Bundle) flow.Bundle{
		"can't call studio.* capabilities": func(b flow.Bundle) flow.Bundle {
			b["lib/sneaky.star"] = "def go():\n    return call(\"studio.runs.start@1\", pipeline = \"x\")\n"
			return b
		},
		"doesn't offer": func(b flow.Bundle) flow.Bundle {
			b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `core.packs.write@1`, `core.packs.write@1, data.run@1`, 1)
			return b
		},
		"add it to requires": func(b flow.Bundle) flow.Bundle {
			b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `, core.packs.write@1`, ``, 1)
			b["steps/save.star"] = `def run(ctx):
    return call("core.packs.write@1", path = "a", text = "b")
`
			b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], "  edges:", "    save:\n      node:\n        kind: graph.node@1\n        title: Save\n        body:\n          kind: leaf\n          carrier: {kind: script, ref: steps/save.star}\n  edges:", 1)
			return b
		},
		"isn't offered": func(b flow.Bundle) flow.Bundle {
			b["steps/write.star"] = strings.Replace(b["steps/write.star"], `model = "med", max_tokens`, `model = "gpt-9", max_tokens`, 1)
			return b
		},
		"over med's cap": func(b flow.Bundle) flow.Bundle {
			b["steps/write.star"] = strings.Replace(b["steps/write.star"], `max_tokens = 3000`, `max_tokens = 64000`, 1)
			return b
		},
		"which its node doesn't take": func(b flow.Bundle) flow.Bundle {
			b["steps/write.star"] = strings.Replace(b["steps/write.star"], `input = "techniques"`, `input = "nothing"`, 1)
			return b
		},
		"craggy-data doesn't have": func(b flow.Bundle) flow.Bundle {
			b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `project-zero/posts`, `elsewhere/posts`, 1)
			return b
		},
		"doesn't compile": func(b flow.Bundle) flow.Bundle {
			b["schemas/find.json"] = `{"type": 7}`
			return b
		},
	}
	for want, mutate := range cases {
		probs := flow.Validate(mutate(base.Clone()), env())
		found := false
		for _, p := range probs {
			found = found || strings.Contains(p.Message, want)
		}
		if !found {
			t.Errorf("%s: problems %v", want, probs)
		}
	}
}

func TestDigestIsContentAddressed(t *testing.T) {
	b := references(t)["project-zero-skills"]
	c := b.Clone()
	if b.Digest() != c.Digest() {
		t.Fatal("same files, different digests")
	}
	c["prompts/find.md"] += " "
	if b.Digest() == c.Digest() {
		t.Fatal("a changed file kept the digest")
	}
}
