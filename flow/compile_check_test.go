package flow_test

import (
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

func TestValidationFindsStarlarkThatDoesNotLoad(t *testing.T) {
	base := canonicalSkillsFlow()
	for _, c := range []struct{ script, want string }{
		{"def run(ctx):\n    return {\"ok\": true}\n", "undefined: true (Starlark spells it True)"},
		{"X = [null]\n", "Starlark spells it None"},
		{"def run(ctx)\n    return 1\n", "got newline, want ':'"},
	} {
		b := base.Clone()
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
	b := base.Clone()
	b["steps/ok.star"] = "def run(ctx):\n    if not ctx:\n        fail(\"no ctx\")\n    return call(\"x.y@1\", a = True, b = None)\n"
	for _, p := range flow.Validate(b, env()) {
		if p.File == "steps/ok.star" {
			t.Errorf("a script that loads: %v", p)
		}
	}
}
