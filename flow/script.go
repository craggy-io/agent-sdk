package flow

import (
	"fmt"
	"strings"

	"go.starlark.net/syntax"

	"github.com/craggy-io/script-services/dialect"
)

// ScriptStep reads a step script whose work is one flow step run through
// Lib, flow.step(ctx, flow.<kind>(...)): what Translate writes and what a
// step added from a kind starts as. ok is false for any other script,
// which is Starlark its author writes and only they change.
func ScriptStep(path, text string) (*Step, bool) {
	_, inner, err := scriptStepCall(path, text)
	if err != nil || inner == nil {
		return nil, false
	}
	s, err := readStep(inner)
	if err != nil {
		return nil, false
	}
	return s, true
}

// SetScriptStep writes s in place of the flow step a step script runs,
// keeping the rest of the script byte for byte.
func SetScriptStep(path, text string, s *Step) (string, error) {
	_, inner, err := scriptStepCall(path, text)
	if err != nil {
		return "", err
	}
	if inner == nil {
		return "", fmt.Errorf("%s isn't one flow step: change it as Starlark", path)
	}
	src := []byte(text)
	lines := lineOffsets(src)
	a, b := inner.Span()
	start, end := offset(src, lines, a), offset(src, lines, b)
	return text[:start] + renderStep(s, 1) + text[end:], nil
}

// scriptStepCall finds run's flow.step(ctx, flow.<kind>(...)) call and the
// flow step inside it; both are nil when the script is anything else.
func scriptStepCall(path, text string) (*syntax.CallExpr, *syntax.CallExpr, error) {
	f, err := dialect.Parse(path, []byte(text))
	if err != nil {
		return nil, nil, err
	}
	for _, stmt := range f.Stmts {
		def, ok := stmt.(*syntax.DefStmt)
		if !ok || def.Name.Name != "run" || len(def.Body) != 1 {
			continue
		}
		ret, ok := def.Body[0].(*syntax.ReturnStmt)
		if !ok {
			return nil, nil, nil
		}
		call, ok := ret.Result.(*syntax.CallExpr)
		if name, _ := callDot(call); !ok || name != "flow.step" || len(call.Args) < 2 {
			return nil, nil, nil
		}
		inner, ok := call.Args[1].(*syntax.CallExpr)
		name, _ := callDot(inner)
		if !ok || !strings.HasPrefix(name, "flow.") {
			return nil, nil, nil
		}
		if _, known := KindOf(strings.TrimPrefix(name, "flow.")); !known {
			return nil, nil, nil
		}
		return call, inner, nil
	}
	return nil, nil, nil
}

// ScriptCalls are the capabilities a step script names: each
// call("<ref>", ...) with a constant ref, and what each flow step it runs
// calls, in the order they are written.
func ScriptCalls(path, text string) []string {
	f, err := dialect.Parse(path, []byte(text))
	if err != nil {
		return nil
	}
	var out []string
	add := func(ref string) {
		if ref != "" && CheckRef(ref) == nil && !contains(out, ref) {
			out = append(out, ref)
		}
	}
	syntax.Walk(f, func(n syntax.Node) bool {
		call, ok := n.(*syntax.CallExpr)
		if !ok {
			return true
		}
		if id, isID := callIdent(call); isID && id == "call" && len(call.Args) > 0 {
			if lit, ok := call.Args[0].(*syntax.Literal); ok {
				if s, ok := lit.Value.(string); ok {
					add(s)
				}
			}
			return true
		}
		if name, _ := callDot(call); strings.HasPrefix(name, "flow.") {
			if _, known := KindOf(strings.TrimPrefix(name, "flow.")); known {
				if s, err := readStep(call); err == nil {
					Walk([]*Step{s}, func(st *Step, _ *Step) { add(st.Calls()) })
					return false
				}
			}
		}
		return true
	})
	return out
}

// scriptNames reports a script that defines run with at least one
// parameter, and the names it defines or loads at the top level.
func scriptNames(path, text string) (hasRun bool, names map[string]bool, err error) {
	f, err := dialect.Parse(path, []byte(text))
	if err != nil {
		return false, nil, err
	}
	names = map[string]bool{}
	for _, stmt := range f.Stmts {
		switch st := stmt.(type) {
		case *syntax.DefStmt:
			names[st.Name.Name] = true
			if st.Name.Name == "run" && len(st.Params) >= 1 {
				hasRun = true
			}
		case *syntax.LoadStmt:
			for _, id := range st.To {
				names[id.Name] = true
			}
		case *syntax.AssignStmt:
			if id, ok := st.LHS.(*syntax.Ident); ok {
				names[id.Name] = true
			}
		}
	}
	return hasRun, names, nil
}

func callDot(call *syntax.CallExpr) (string, bool) {
	if call == nil {
		return "", false
	}
	dot, ok := call.Fn.(*syntax.DotExpr)
	if !ok {
		return "", false
	}
	x, ok := dot.X.(*syntax.Ident)
	if !ok {
		return "", false
	}
	return x.Name + "." + dot.Name.Name, true
}

func callIdent(call *syntax.CallExpr) (string, bool) {
	if call == nil {
		return "", false
	}
	id, ok := call.Fn.(*syntax.Ident)
	if !ok {
		return "", false
	}
	return id.Name, true
}
