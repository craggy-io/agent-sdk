package flow_test

import (
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

// A .star file that doesn't load is a problem before a run finds it: a
// syntax error, or JSON's true/false/null where Starlark has True/False/None.
func TestValidationFindsStarlarkThatDoesNotLoad(t *testing.T) {
	base := references(t)["project-zero-skills"]
	for _, c := range []struct{ script, want string }{
		{"def run(ctx):\n    return {\"ok\": true}\n", "undefined: true (Starlark spells it True)"},
		{"X = [null]\n", "Starlark spells it None"},
		{"def run(ctx)\n    return 1\n", "got newline, want ':'"},
	} {
		b := flow.Bundle{}
		for k, v := range base {
			b[k] = v
		}
		b["steps/extra.star"] = c.script
		probs := flow.Validate(b, env())
		found := false
		for _, p := range probs {
			if p.File == "steps/extra.star" && strings.Contains(p.Message, c.want) {
				found = true
			}
		}
		if !found {
			t.Errorf("%q: problems %v, want one saying %q", c.script, probs, c.want)
		}
	}
	// Names the host predeclares (call, fail, ...) aren't known here, and
	// aren't problems.
	b := flow.Bundle{}
	for k, v := range base {
		b[k] = v
	}
	b["steps/ok.star"] = "def run(ctx):\n    if not ctx:\n        fail(\"no ctx\")\n    return call(\"x.y@1\", a = True, b = None)\n"
	for _, p := range flow.Validate(b, env()) {
		if p.File == "steps/ok.star" {
			t.Errorf("a script that loads: %v", p)
		}
	}
}
