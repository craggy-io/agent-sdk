package flow

import (
	"fmt"
	"sort"
	"strings"

	"go.starlark.net/syntax"

	"github.com/craggy-io/script-services/dialect"
)

// CodeFile holds what a legacy pipeline.star defined besides its header,
// STEPS and run: the functions its Code steps call, loaded by their
// steps' scripts.
const CodeFile = "lib/code.star"

// Translation is a legacy pipeline read as a definition. When it can't be
// done faithfully, Translated is false, Reason says why, and Bundle is the
// original, unchanged.
type Translation struct {
	Bundle     Bundle `json:"-"`
	Translated bool   `json:"translated"`
	Reason     string `json:"reason,omitempty"`
	// Steps are the definition's steps, one per top-level flow step.
	Steps int `json:"steps,omitempty"`
}

// Translate turns a legacy pipeline.star into pipeline.yaml with a script
// per step that runs exactly the flow step it was, through Lib's
// flow.step, over the variables it read, now taken from the steps that
// made them. It refuses, keeping the original, a pipeline it can't
// translate faithfully: a hand-written run(), a file that uses STEPS
// elsewhere, a Code step that changes the variables other steps read, a
// step id a definition can't hold, or a variable named like an input.
// A bundle that is already a definition is returned as it is.
func Translate(b Bundle) Translation {
	if b.IsDefinition() {
		return Translation{Bundle: b, Translated: true}
	}
	refuse := func(format string, args ...any) Translation {
		return Translation{Bundle: b, Reason: fmt.Sprintf(format, args...)}
	}
	src, ok := b[FileName]
	if !ok {
		return refuse("it has no %s", FileName)
	}
	f, err := dialect.Parse(FileName, []byte(src))
	if err != nil {
		return refuse("%s doesn't parse: %v", FileName, err)
	}
	h, err := ReadHeader([]byte(src))
	if err != nil {
		return refuse("%v", err)
	}
	fl, err := ReadFlow([]byte(src))
	if err != nil {
		return refuse("%v", err)
	}
	if !fl.HasSteps() {
		return refuse("its run() is hand-written Starlark with no STEPS list, so it has no steps to give scripts of their own")
	}
	lines := lineOffsets([]byte(src))

	var cut []textSpan
	var runDef *syntax.DefStmt
	for _, stmt := range f.Stmts {
		a, e := stmt.Span()
		sp := textSpan{offset([]byte(src), lines, a), offset([]byte(src), lines, e)}
		switch st := stmt.(type) {
		case *syntax.DefStmt:
			if st.Name.Name == "run" {
				runDef = st
				cut = append(cut, sp)
			}
		case *syntax.AssignStmt:
			if id, ok := st.LHS.(*syntax.Ident); ok && id.Name == "STEPS" {
				cut = append(cut, sp)
			}
		case *syntax.ExprStmt:
			if call, ok := st.X.(*syntax.CallExpr); ok {
				if id, isID := callIdent(call); isID && id == "pipeline" {
					cut = append(cut, sp)
				}
			}
		}
	}
	if runDef == nil || !runsSteps(runDef) {
		return refuse("its run() does more than flow.run(ctx, STEPS), so the order and wiring are in Starlark the definition can't hold")
	}
	for _, stmt := range f.Stmts {
		if as, ok := stmt.(*syntax.AssignStmt); ok {
			if id, ok := as.LHS.(*syntax.Ident); ok && id.Name == "STEPS" {
				continue
			}
		}
		if st, ok := stmt.(*syntax.DefStmt); ok && st.Name.Name == "run" {
			continue
		}
		used := false
		syntax.Walk(stmt, func(n syntax.Node) bool {
			if id, ok := n.(*syntax.Ident); ok && id.Name == "STEPS" {
				used = true
			}
			return !used
		})
		if used {
			return refuse("it reads STEPS outside the flow, so changing the steps would change what that code does")
		}
	}
	defs := map[string]*syntax.DefStmt{}
	for _, stmt := range f.Stmts {
		if st, ok := stmt.(*syntax.DefStmt); ok {
			defs[st.Name.Name] = st
		}
	}
	var fns []string
	var reason string
	Walk(fl.Steps, func(s *Step, _ *Step) {
		if reason != "" {
			return
		}
		if !stepIDPattern.MatchString(s.ID()) || s.ID() == "input" {
			reason = fmt.Sprintf("step id %q can't name a step of a definition", s.ID())
			return
		}
		if s.Kind != "code" {
			return
		}
		r, _ := s.Get("fn")
		name, ok := r.(Ref)
		def := defs[string(name)]
		if !ok || def == nil {
			reason = fmt.Sprintf("Code step %s calls %v, which pipeline.star doesn't define", s.ID(), r)
			return
		}
		if mutatesParam(def) {
			reason = fmt.Sprintf("Code step %s's function %s changes the variables other steps read, so its effect isn't one output a later step could take", s.ID(), name)
			return
		}
		if !contains(fns, string(name)) {
			fns = append(fns, string(name))
		}
	})
	if reason != "" {
		return refuse("%s", reason)
	}
	for _, s := range fl.Steps {
		if _, taken := b[ScriptPath(s.ID())]; taken {
			return refuse("%s already exists, and step %s's script would go there", ScriptPath(s.ID()), s.ID())
		}
	}
	if len(fns) > 0 {
		if _, taken := b[CodeFile]; taken {
			return refuse("%s already exists, and its Code steps' functions would go there", CodeFile)
		}
	}

	// made is the source of each variable so far: the step that made it
	// last, or a field of the For each that gathered it.
	made := map[string]string{}
	var order []string
	define := func(name, source string) {
		if _, ok := made[name]; !ok {
			order = append(order, name)
		}
		made[name] = source
	}
	out := b.Clone()
	delete(out, FileName)
	d := &Definition{Title: h.Title, Description: h.Description, Inputs: h.Inputs, InputOrder: h.InputOrder, Requires: h.Requires}
	if d.Requires == nil {
		d.Requires = []string{}
	}
	datasets := 0
	for _, s := range fl.Steps {
		def := StepDef{ID: s.ID(), Title: s.String("title"), Carrier: Carrier{Script: ScriptPath(s.ID())}, Inputs: map[string]string{}}
		take := func(name, source string) {
			if _, ok := def.Inputs[name]; !ok {
				def.InputOrder = append(def.InputOrder, name)
			}
			def.Inputs[name] = source
		}
		reads, inputs, all := stepNeeds(s)
		if all {
			for _, v := range order {
				take(v, made[v])
			}
		}
		for _, v := range reads {
			if source, ok := made[v]; ok {
				take(v, source)
			}
		}
		for _, in := range inputs {
			if _, taken := def.Inputs[in]; taken {
				return refuse("step %s reads both input %s and a variable of that name, and its script would take them by one name", s.ID(), in)
			}
			take(in, InputSource+in)
		}
		extra := ""
		if s.Kind == Dataset {
			datasets++
			extra = fmt.Sprintf(", order = %d", datasets)
		}
		out[def.Carrier.Script] = translatedScript(s, fns, extra)
		if s.Kind == "for_each" {
			for _, v := range loopOutputs(s.Steps()) {
				define(v, s.ID()+"."+v)
			}
		} else if o := s.Output(); o != "" {
			define(o, s.ID())
		}
		d.Steps = append(d.Steps, def)
	}
	if len(fns) > 0 {
		out[CodeFile] = codeModule(src, cut)
	}
	out[DefinitionFile] = d.Render()
	return Translation{Bundle: out, Translated: true, Steps: len(d.Steps)}
}

// runsSteps reports run(ctx) whose whole body is return flow.run(ctx, STEPS).
func runsSteps(def *syntax.DefStmt) bool {
	if len(def.Params) != 1 || len(def.Body) != 1 {
		return false
	}
	param, ok := def.Params[0].(*syntax.Ident)
	if !ok {
		return false
	}
	ret, ok := def.Body[0].(*syntax.ReturnStmt)
	if !ok || ret.Result == nil {
		return false
	}
	call, ok := ret.Result.(*syntax.CallExpr)
	if name, _ := callDot(call); !ok || name != "flow.run" || len(call.Args) != 2 {
		return false
	}
	a, ok1 := call.Args[0].(*syntax.Ident)
	s, ok2 := call.Args[1].(*syntax.Ident)
	return ok1 && ok2 && a.Name == param.Name && s.Name == "STEPS"
}

// mutatesParam reports a function that assigns into, or calls a mutating
// method on, its first parameter: the variables a Code step is handed.
func mutatesParam(def *syntax.DefStmt) bool {
	if len(def.Params) == 0 {
		return false
	}
	p, ok := def.Params[0].(*syntax.Ident)
	if !ok {
		return false
	}
	isParam := func(e syntax.Expr) bool {
		id, ok := e.(*syntax.Ident)
		return ok && id.Name == p.Name
	}
	found := false
	syntax.Walk(def, func(n syntax.Node) bool {
		switch x := n.(type) {
		case *syntax.AssignStmt:
			if ix, ok := x.LHS.(*syntax.IndexExpr); ok && isParam(ix.X) {
				found = true
			}
		case *syntax.CallExpr:
			if dot, ok := x.Fn.(*syntax.DotExpr); ok && isParam(dot.X) {
				switch dot.Name.Name {
				case "update", "pop", "clear", "setdefault", "popitem":
					found = true
				}
			}
		}
		return !found
	})
	return found
}

// stepNeeds are the variables a step reads from steps before it, the
// pipeline inputs its read steps read, and whether it is handed every
// variable (a Code step's function is).
func stepNeeds(s *Step) (reads, inputs []string, all bool) {
	add := func(list *[]string, v string) {
		if v != "" && !contains(*list, v) {
			*list = append(*list, v)
		}
	}
	var walk func(steps []*Step, local map[string]bool)
	walk = func(steps []*Step, local map[string]bool) {
		for _, st := range steps {
			switch st.Kind {
			case "code":
				all = true
			case "read":
				add(&inputs, st.String("input"))
			}
			for _, r := range st.Reads() {
				if !local[r] {
					add(&reads, r)
				}
			}
			if st.Kind == "for_each" {
				inner := make(map[string]bool, len(local)+1)
				for k := range local {
					inner[k] = true
				}
				inner[st.String("item")] = true
				walk(st.Steps(), inner)
				for _, v := range loopOutputs(st.Steps()) {
					local[v] = true
				}
			} else if o := st.Output(); o != "" {
				local[o] = true
			}
		}
	}
	walk([]*Step{s}, map[string]bool{})
	return reads, inputs, all
}

// loopOutputs are the variables a For each gathers, as Lib names them.
func loopOutputs(steps []*Step) []string {
	var out []string
	pending := append([]*Step{}, steps...)
	for len(pending) > 0 {
		st := pending[0]
		pending = pending[1:]
		if st.Kind == "for_each" {
			pending = append(append([]*Step{}, st.Steps()...), pending...)
			continue
		}
		if o := st.Output(); o != "" && !contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func translatedScript(s *Step, fns []string, extra string) string {
	var b strings.Builder
	title := s.String("title")
	if title == "" {
		title = s.ID()
	}
	b.WriteString(`"""` + strings.ReplaceAll(title, `"""`, `'''`) + `."""` + "\n\n")
	b.WriteString("load(" + quote(Module) + ", \"flow\")\n")
	var used []string
	Walk([]*Step{s}, func(st *Step, _ *Step) {
		if r, ok := st.Get("fn"); ok {
			if name, ok := r.(Ref); ok && contains(fns, string(name)) && !contains(used, string(name)) {
				used = append(used, string(name))
			}
		}
	})
	if len(used) > 0 {
		sort.Strings(used)
		parts := make([]string, len(used))
		for i, u := range used {
			parts[i] = quote(u)
		}
		b.WriteString("load(" + quote(CodeFile) + ", " + strings.Join(parts, ", ") + ")\n")
	}
	b.WriteString("\ndef run(ctx):\n")
	b.WriteString("    return flow.step(ctx, " + renderStep(s, 1) + extra + ")\n")
	return b.String()
}

// codeModule is pipeline.star without its header, STEPS and run.
func codeModule(src string, cut []textSpan) string {
	sort.Slice(cut, func(i, j int) bool { return cut[i].a < cut[j].a })
	var b strings.Builder
	at := 0
	for _, c := range cut {
		b.WriteString(src[at:c.a])
		at = c.b
	}
	b.WriteString(src[at:])
	text := b.String()
	for strings.Contains(text, "\n\n\n\n") {
		text = strings.ReplaceAll(text, "\n\n\n\n", "\n\n\n")
	}
	return strings.TrimSpace(text) + "\n"
}

// textSpan is a stretch of a file, in bytes.
type textSpan struct{ a, b int }
