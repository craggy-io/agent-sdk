package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// Op is one edit to a pipeline, as an editor or an agent sends it. Every
// op changes pipeline.yaml or one file: the order and wiring of steps are
// the definition's, a step's work is its script's.
//
//	{"op": "add", "def": {"id", "title", "script", "inputs", "after"}, "after": "<id>"|""}
//	{"op": "add", "step": {"kind": ..., ...}, "after": "<id>"|""}   a step whose script runs one flow step
//	{"op": "edit", "id": "<id>", "set": {"title": ..., "inputs": {...}, "after": [...], "script": ..., "id": ...}}
//	{"op": "edit", "id": "<flow step id>", "set": {"model": "low"}}  an argument of the flow step a script runs
//	{"op": "move", "id": "<id>", "after": "<id>"|""}
//	{"op": "remove", "id": "<id>"}
//	{"op": "file", "path": "steps/x.star", "text": "..."}            (text null removes it; pipeline.yaml is checked)
//	{"op": "input", "name": "posts", "input": {...}}                  (input null removes it)
//	{"op": "title", "title": "..."}
//
// "after" of add and move puts the step after that one in the list, first
// when empty. The list's order is the order of steps that don't need each
// other; what a step takes or names in its after runs before it whatever
// the list says.
type Op struct {
	Op     string                     `json:"op"`
	ID     string                     `json:"id,omitempty"`
	Def    *StepDef                   `json:"def,omitempty"`
	Step   *Step                      `json:"step,omitempty"`
	After  string                     `json:"after,omitempty"`
	Parent string                     `json:"parent,omitempty"`
	Set    map[string]json.RawMessage `json:"set,omitempty"`
	Path   string                     `json:"path,omitempty"`
	Text   *string                    `json:"text,omitempty"`
	Name   string                     `json:"name,omitempty"`
	Input  *Input                     `json:"input,omitempty"`
	Title  string                     `json:"title,omitempty"`
}

// defFields are what an edit op sets on a step of the definition; any
// other field is an argument of the flow step its script runs.
var defFields = []string{"id", "title", "script", "capability", "agent", "goal", "workflow", "flow", "inputs", "with", "after",
	"forEach", "key", "when", "else", "gates", "limits", "emits", "station", "accepts", "requires", "show", "guidance", "output", "follows"}

// runFields are the fields that say what runs a step: setting one clears
// the others.
var runFields = []string{"script", "capability", "agent", "workflow", "flow", "station"}

// Apply returns the bundle with the ops applied, and a one-line summary of
// what changed. The bundle passed in is unchanged. A legacy pipeline.star
// is translated first (Translate), so its first edit leaves a definition;
// one that can't be translated faithfully isn't edited at all.
func Apply(b Bundle, ops []Op) (Bundle, string, error) {
	var said []string
	if IsLegacy(b) {
		up, note, err := Upgrade(b)
		if err != nil {
			return nil, "", err
		}
		b = up
		said = append(said, note)
	}
	out := b.Clone()
	d, err := out.Definition()
	if err != nil {
		return nil, "", err
	}
	dirty := false
	scripts := len(said) > 0
	for i, op := range ops {
		fail := func(format string, args ...any) (Bundle, string, error) {
			return nil, "", fmt.Errorf("op %d: %s", i, fmt.Sprintf(format, args...))
		}
		switch op.Op {
		case "add":
			if op.Parent != "" {
				path, err := addInLoop(out, d, op)
				if err != nil {
					return fail("%v", err)
				}
				scripts = true
				said = append(said, "added "+op.Step.ID()+" in "+path)
				break
			}
			s, script, err := newStep(out, d, op)
			if err != nil {
				return fail("%v", err)
			}
			if d.Step(s.ID) != nil {
				return fail("a step %q already exists", s.ID)
			}
			if _, exists := out[s.Carrier.Script]; s.Carrier.Script != "" && !exists {
				out[s.Carrier.Script] = script
				scripts = true
			}
			at, err := position(d, op.After)
			if err != nil {
				return fail("%v", err)
			}
			d.Steps = append(d.Steps[:at], append([]StepDef{s}, d.Steps[at:]...)...)
			dirty = true
			said = append(said, "added "+defLabel(s))
		case "edit":
			s := d.Step(op.ID)
			if s == nil {
				path, err := editScriptStep(out, d, op.ID, op.Set)
				if err != nil {
					return fail("%v", err)
				}
				scripts = true
				said = append(said, "changed "+op.ID+" in "+path)
				break
			}
			names, err := editStep(out, d, s, op.Set)
			if err != nil {
				return fail("%v", err)
			}
			dirty = true
			scripts = true
			said = append(said, "changed the "+strings.Join(sorted(names), ", ")+" of "+defLabel(*s))
		case "move":
			s := d.Step(op.ID)
			if s == nil {
				return fail("no step %q", op.ID)
			}
			moved := *s
			d.Steps = withoutStep(d.Steps, op.ID)
			at, err := position(d, op.After)
			if err != nil {
				return fail("%v", err)
			}
			d.Steps = append(d.Steps[:at], append([]StepDef{moved}, d.Steps[at:]...)...)
			dirty = true
			said = append(said, "moved "+defLabel(moved))
		case "remove":
			s := d.Step(op.ID)
			if s == nil {
				path, err := removeInLoop(out, d, op.ID)
				if err != nil {
					return fail("%v", err)
				}
				scripts = true
				said = append(said, "removed "+op.ID+" from "+path)
				break
			}
			gone := *s
			d.Steps = withoutStep(d.Steps, op.ID)
			for j := range d.Steps {
				d.Steps[j].After = without(d.Steps[j].After, op.ID)
			}
			// What the flow answered from the step goes with it.
			for name, src := range d.Outputs {
				if src == op.ID || strings.HasPrefix(src, op.ID+".") {
					delete(d.Outputs, name)
					d.OutputOrder = without(d.OutputOrder, name)
				}
			}
			used := false
			for _, other := range d.Steps {
				used = used || other.Carrier.Script == gone.Carrier.Script
			}
			if !used {
				delete(out, gone.Carrier.Script)
			}
			dirty = true
			scripts = true
			said = append(said, "removed "+defLabel(gone))
		case "file":
			if err := CheckPath(op.Path); err != nil {
				return fail("%v", err)
			}
			switch {
			case op.Path == FileName || op.Path == LegacyDefinitionFile:
				return fail("a flow is declared in %s, and its steps' scripts do the work: it has no %s", DefinitionFile, op.Path)
			case op.Path == DefinitionFile:
				if op.Text == nil {
					return fail("%s can't be removed", DefinitionFile)
				}
				nd, err := ReadDefinition([]byte(*op.Text))
				if err != nil {
					return fail("%v", err)
				}
				d = nd
				out[DefinitionFile] = *op.Text
				dirty = false
				said = append(said, "rewrote "+DefinitionFile)
				// A step written into the source whose script isn't there
				// yet starts from the template, as an added one does.
				for _, s := range d.Steps {
					if s.Carrier.Script == "" {
						continue
					}
					if _, ok := out[s.Carrier.Script]; !ok && checkScriptPath(s.Carrier.Script) == nil {
						out[s.Carrier.Script] = StepTemplate(s)
						scripts = true
						said = append(said, "wrote "+s.Carrier.Script)
					}
				}
				continue
			case op.Text == nil:
				delete(out, op.Path)
				said = append(said, "removed "+op.Path)
			default:
				if len(*op.Text) > MaxFileBytes {
					return fail("%s is too large", op.Path)
				}
				_, existed := out[op.Path]
				out[op.Path] = *op.Text
				if existed {
					said = append(said, "rewrote "+op.Path)
				} else {
					said = append(said, "wrote "+op.Path)
				}
			}
			if strings.HasSuffix(op.Path, ".star") {
				scripts = true
			}
		case "input":
			if op.Input == nil {
				delete(d.Inputs, op.Name)
				d.InputOrder = without(d.InputOrder, op.Name)
				said = append(said, "removed input "+op.Name)
			} else {
				if !nameRE.MatchString(op.Name) {
					return fail("an input's name is a letter or _ then letters, digits or _")
				}
				if _, ok := d.Inputs[op.Name]; !ok {
					d.InputOrder = append(d.InputOrder, op.Name)
				}
				d.Inputs[op.Name] = *op.Input
				said = append(said, "set input "+op.Name)
			}
			dirty = true
		case "title":
			d.Title = op.Title
			dirty = true
			said = append(said, "renamed it")
		default:
			return fail("unknown op %q", op.Op)
		}
	}
	if scripts {
		// What the steps' scripts call joins requires, so an edit never
		// leaves the header behind. Nothing is removed: a script may call
		// a capability it names at run time.
		before := len(d.Requires)
		d.Requires = ScriptNeeds(out, d)
		dirty = dirty || len(d.Requires) != before
	}
	if dirty {
		out[DefinitionFile] = d.Render()
	}
	if len(out) > MaxFiles {
		return nil, "", fmt.Errorf("a pipeline has at most %d files", MaxFiles)
	}
	return out, summarize(said), nil
}

// ScriptNeeds is requires with every capability the steps' scripts name
// added (ScriptCalls), in the order the steps are listed.
func ScriptNeeds(b Bundle, d *Definition) []string {
	out := append([]string{}, d.Requires...)
	for _, s := range d.Steps {
		for _, c := range ScriptCalls(s.Carrier.Script, b[s.Carrier.Script]) {
			if !contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

// newStep is the step an add op makes and its script, when the bundle
// doesn't hold that script yet: a template for a step given by its
// definition, or one flow step for a step given by kind, wired to the
// steps and inputs its variables are named after.
func newStep(b Bundle, d *Definition, op Op) (StepDef, string, error) {
	switch {
	case op.Def != nil:
		s := *op.Def
		if err := checkStepDef(s); err != nil {
			return s, "", err
		}
		s.InputOrder = orderOf(s.InputOrder, s.Inputs)
		if s.Kind() != "" && s.Kind() != RunScript {
			return s, "", nil
		}
		if s.Carrier.Script == "" {
			s.Carrier.Script = ScriptPath(s.ID)
		}
		if err := checkScriptPath(s.Carrier.Script); err != nil {
			return s, "", err
		}
		return s, StepTemplate(s), nil
	case op.Step != nil:
		fs := op.Step
		s := StepDef{ID: fs.ID(), Title: fs.String("title"), Carrier: Carrier{Script: ScriptPath(fs.ID())}}
		if err := checkStepDef(s); err != nil {
			return s, "", err
		}
		if fs.Kind == "code" {
			return s, "", fmt.Errorf("a Code step is a step of its own now: add a step and write its script")
		}
		reads, inputs, _ := stepNeeds(fs)
		take := func(name, source string) {
			if s.Inputs == nil {
				s.Inputs = map[string]string{}
			}
			if _, ok := s.Inputs[name]; !ok {
				s.InputOrder = append(s.InputOrder, name)
				s.Inputs[name] = source
			}
		}
		for _, in := range inputs {
			take(in, InputSource+in)
		}
		for _, v := range reads {
			if src := producer(b, d, v); src != "" {
				take(v, src)
			} else if hasInput(d, v) {
				take(v, InputSource+v)
			}
		}
		extra := ""
		if fs.Kind == Dataset {
			n := 1
			for _, other := range d.Steps {
				if st, ok := ScriptStep(other.Carrier.Script, b[other.Carrier.Script]); ok && st.Kind == Dataset {
					n++
				}
			}
			extra = fmt.Sprintf(", order = %d", n)
		}
		return s, translatedScript(fs, nil, extra), nil
	}
	return StepDef{}, "", fmt.Errorf("add needs a def or a step")
}

// producer is the source of a variable a new flow step reads: the latest
// step whose flow step outputs it, or whose For each gathers it, else a
// step called by its name.
func producer(b Bundle, d *Definition, v string) string {
	for i := len(d.Steps) - 1; i >= 0; i-- {
		s := d.Steps[i]
		fs, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script])
		if !ok {
			continue
		}
		if fs.Kind == "for_each" {
			if contains(loopOutputs(fs.Steps()), v) {
				return s.ID + "." + v
			}
		} else if fs.Output() == v {
			return s.ID
		}
	}
	if d.Step(v) != nil {
		return v
	}
	return ""
}

func hasInput(d *Definition, name string) bool {
	_, ok := d.Inputs[name]
	return ok
}

func checkStepDef(s StepDef) error {
	if !stepIDPattern.MatchString(s.ID) || s.ID == "input" {
		return fmt.Errorf("a step id is a letter or _ then letters, digits, _ or -, and not \"input\"")
	}
	for name, src := range s.Inputs {
		if !nameRE.MatchString(name) {
			return fmt.Errorf("%q can't name what a step takes", name)
		}
		if _, err := ReadSource(src); err != nil {
			return err
		}
	}
	return nil
}

// clearRun takes away what runs s, its script too when no other step
// runs it, so another kind can be set.
func clearRun(b Bundle, d *Definition, s *StepDef) {
	if s.Carrier.Script != "" {
		shared := false
		for _, other := range d.Steps {
			shared = shared || (other.ID != s.ID && other.Carrier.Script == s.Carrier.Script)
		}
		if !shared {
			delete(b, s.Carrier.Script)
		}
	}
	s.Carrier.Script, s.Carrier.Capability, s.Carrier.Agent, s.Carrier.Goal, s.Carrier.Workflow, s.Carrier.Flow, s.Carrier.Station = "", "", "", "", "", "", ""
}

func setString(s *StepDef, name, v string) {
	switch name {
	case "capability":
		s.Carrier.Capability = v
	case "agent":
		s.Carrier.Agent = v
	case "goal":
		s.Carrier.Goal = v
	case "workflow":
		s.Carrier.Workflow = v
	case "flow":
		s.Carrier.Flow = v
	case "station":
		s.Carrier.Station = v
	case "follows":
		s.Follows = v
	case "key":
		s.Key = v
	case "else":
		s.Else = v
	}
}

func checkScriptPath(p string) error {
	if err := CheckPath(p); err != nil {
		return err
	}
	if !strings.HasSuffix(p, ".star") || p == FileName {
		return fmt.Errorf("a step's script is a .star file other than %s", FileName)
	}
	return nil
}

// editStep sets the definition fields of a step, and passes any other
// field to the flow step its script runs.
func editStep(b Bundle, d *Definition, s *StepDef, set map[string]json.RawMessage) ([]string, error) {
	var names []string
	args := map[string]json.RawMessage{}
	for name, raw := range set {
		names = append(names, name)
		if !contains(defFields, name) {
			args[name] = raw
			continue
		}
		switch name {
		case "title":
			var t string
			if err := json.Unmarshal(raw, &t); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("title is a string")
			}
			s.Title = t
		case "after":
			var after []string
			if err := json.Unmarshal(raw, &after); err != nil {
				return nil, fmt.Errorf("after is a list of step ids")
			}
			s.After = after
		case "inputs":
			m, order, err := orderedStrings(raw)
			if err != nil {
				return nil, fmt.Errorf("inputs is a mapping of names to sources: %v", err)
			}
			s.Inputs, s.InputOrder = m, order
			if err := checkStepDef(*s); err != nil {
				return nil, err
			}
		case "capability", "agent", "goal", "workflow", "flow", "station", "follows", "key", "else":
			var v string
			if err := json.Unmarshal(raw, &v); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("%s is a string", name)
			}
			if contains(runFields, name) && v != "" {
				clearRun(b, d, s)
			}
			setString(s, name, v)
		case "forEach":
			var each Each
			if err := json.Unmarshal(raw, &each); err == nil && string(raw) != "null" && raw[0] == '{' {
				s.ForEach, s.Each = "", &each
				continue
			}
			var v string
			if err := json.Unmarshal(raw, &v); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("forEach is a source, or {from, type|rows, where, key}")
			}
			s.ForEach, s.Each = v, nil
		case "accepts", "requires", "guidance":
			var list []string
			if err := json.Unmarshal(raw, &list); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("%s is a list of strings", name)
			}
			switch name {
			case "accepts":
				s.Accepts = list
			case "requires":
				s.Requires = list
			default:
				s.Carrier.Guidance = list
			}
		case "show", "output":
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("%s is a mapping", name)
			}
			if name == "show" {
				s.Show = m
			} else {
				s.Carrier.Output = m
			}
		case "with", "when", "limits":
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, fmt.Errorf("%s: %v", name, err)
			}
			switch name {
			case "when":
				s.When = v
			case "with":
				m, ok := v.(map[string]any)
				if v != nil && !ok {
					return nil, fmt.Errorf("with is a mapping of names to values")
				}
				s.With = m
			case "limits":
				m, ok := v.(map[string]any)
				if v != nil && !ok {
					return nil, fmt.Errorf("limits is a mapping: usd, minutes")
				}
				s.Limits = m
			}
		case "gates":
			var gates []Gate
			if err := json.Unmarshal(raw, &gates); err != nil {
				return nil, fmt.Errorf("gates is a list of {at, when, else}: %v", err)
			}
			s.Gates = gates
		case "emits":
			var emits []string
			if err := json.Unmarshal(raw, &emits); err != nil {
				return nil, fmt.Errorf("emits is a list of types")
			}
			s.Emits = emits
		case "script":
			var p string
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, fmt.Errorf("script is a path")
			}
			if err := checkScriptPath(p); err != nil {
				return nil, err
			}
			if s.Carrier.Script == "" {
				clearRun(b, d, s)
				if _, ok := b[p]; !ok {
					t := *s
					t.Carrier.Script = p
					b[p] = StepTemplate(t)
				}
				s.Carrier.Script = p
				continue
			}
			if _, ok := b[p]; !ok {
				// A script given a new path moves there.
				b[p] = b[s.Carrier.Script]
				shared := false
				for _, other := range d.Steps {
					shared = shared || (other.ID != s.ID && other.Carrier.Script == s.Carrier.Script)
				}
				if !shared {
					delete(b, s.Carrier.Script)
				}
			}
			s.Carrier.Script = p
		}
	}
	// A new id last, so the other fields are set on the step as it was
	// found, and every step that takes it or runs after it follows it.
	if raw, ok := set["id"]; ok {
		var id string
		if err := json.Unmarshal(raw, &id); err != nil {
			return nil, fmt.Errorf("id is a string")
		}
		if id != s.ID {
			if d.Step(id) != nil {
				return nil, fmt.Errorf("a step %q already exists", id)
			}
			if err := checkStepDef(StepDef{ID: id}); err != nil {
				return nil, err
			}
			old := s.ID
			s.ID = id
			for j := range d.Steps {
				o := &d.Steps[j]
				for k, a := range o.After {
					if a == old {
						o.After[k] = id
					}
				}
				for name, src := range o.Inputs {
					if src == old || strings.HasPrefix(src, old+".") {
						o.Inputs[name] = id + strings.TrimPrefix(src, old)
					}
				}
				if o.ForEach == old || strings.HasPrefix(o.ForEach, old+".") {
					o.ForEach = id + strings.TrimPrefix(o.ForEach, old)
				}
			}
			for name, src := range d.Outputs {
				if src == old || strings.HasPrefix(src, old+".") {
					d.Outputs[name] = id + strings.TrimPrefix(src, old)
				}
			}
		}
	}
	if len(args) > 0 {
		fs, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script])
		if !ok {
			return nil, fmt.Errorf("%s isn't one flow step, so %s are changed in the script itself", s.Carrier.Script, strings.Join(sorted(keys(args)), ", "))
		}
		if err := setArgs(fs, args); err != nil {
			return nil, err
		}
		text, err := SetScriptStep(s.Carrier.Script, b[s.Carrier.Script], fs)
		if err != nil {
			return nil, err
		}
		b[s.Carrier.Script] = text
	}
	return names, nil
}

// editScriptStep changes the arguments of a flow step named id inside a
// step's script: one run by flow.step, or one inside its For each.
func editScriptStep(b Bundle, d *Definition, id string, set map[string]json.RawMessage) (string, error) {
	for _, s := range d.Steps {
		root, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script])
		if !ok {
			continue
		}
		target := Find([]*Step{root}, id)
		if target == nil {
			continue
		}
		if err := setArgs(target, set); err != nil {
			return "", err
		}
		text, err := SetScriptStep(s.Carrier.Script, b[s.Carrier.Script], root)
		if err != nil {
			return "", err
		}
		b[s.Carrier.Script] = text
		return s.Carrier.Script, nil
	}
	return "", fmt.Errorf("no step %q", id)
}

// addInLoop puts a flow step inside the For each parent that a step's
// script runs, after the flow step `after` there (first when empty).
func addInLoop(b Bundle, d *Definition, op Op) (string, error) {
	if op.Step == nil {
		return "", fmt.Errorf("only a flow step goes inside a For each")
	}
	for _, s := range d.Steps {
		root, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script])
		if !ok {
			continue
		}
		loop := Find([]*Step{root}, op.Parent)
		if loop == nil {
			continue
		}
		if loop.Kind != "for_each" {
			return "", fmt.Errorf("%s isn't a For each", op.Parent)
		}
		if Find([]*Step{root}, op.Step.ID()) != nil {
			return "", fmt.Errorf("a step %q already exists", op.Step.ID())
		}
		inner := loop.Steps()
		at := 0
		if op.After != "" {
			at = -1
			for i, x := range inner {
				if x.ID() == op.After {
					at = i + 1
				}
			}
			if at < 0 {
				return "", fmt.Errorf("no step %q in %s to put it after", op.After, op.Parent)
			}
		}
		next := append([]*Step{}, inner[:at]...)
		next = append(next, op.Step)
		loop.Set("steps", append(next, inner[at:]...))
		text, err := SetScriptStep(s.Carrier.Script, b[s.Carrier.Script], root)
		if err != nil {
			return "", err
		}
		b[s.Carrier.Script] = text
		return s.Carrier.Script, nil
	}
	return "", fmt.Errorf("no For each %q", op.Parent)
}

// removeInLoop takes the flow step id out of the For each a step's script
// runs.
func removeInLoop(b Bundle, d *Definition, id string) (string, error) {
	for _, s := range d.Steps {
		root, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script])
		if !ok || root.ID() == id || Find([]*Step{root}, id) == nil {
			continue
		}
		var drop func(steps []*Step) []*Step
		drop = func(steps []*Step) []*Step {
			out := steps[:0:0]
			for _, st := range steps {
				if st.ID() == id {
					continue
				}
				if inner := st.Steps(); inner != nil {
					st.Set("steps", drop(inner))
				}
				out = append(out, st)
			}
			return out
		}
		root.Set("steps", drop(root.Steps()))
		text, err := SetScriptStep(s.Carrier.Script, b[s.Carrier.Script], root)
		if err != nil {
			return "", err
		}
		b[s.Carrier.Script] = text
		return s.Carrier.Script, nil
	}
	return "", fmt.Errorf("no step %q", id)
}

func setArgs(s *Step, set map[string]json.RawMessage) error {
	for name, raw := range set {
		if name == "kind" || name == "steps" || name == "id" {
			return fmt.Errorf("%s can't be edited; write the script", name)
		}
		v, err := fromJSON(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if v == nil {
			s.Args = removeArg(s.Args, name)
		} else {
			s.Set(name, v)
		}
	}
	return nil
}

// orderedStrings reads a JSON object of strings keeping its keys' order.
func orderedStrings(raw json.RawMessage) (map[string]string, []string, error) {
	if string(bytes.TrimSpace(raw)) == "null" {
		return nil, nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, nil, fmt.Errorf("not an object")
	}
	m := map[string]string{}
	var order []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, nil, err
		}
		k, _ := t.(string)
		var v string
		if err := dec.Decode(&v); err != nil {
			return nil, nil, fmt.Errorf("%s's source is a string", k)
		}
		if _, dup := m[k]; !dup {
			order = append(order, k)
		}
		m[k] = v
	}
	return m, order, nil
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// position is where a step put after `after` goes: first when empty.
func position(d *Definition, after string) (int, error) {
	if after == "" {
		return 0, nil
	}
	for i, s := range d.Steps {
		if s.ID == after {
			return i + 1, nil
		}
	}
	return 0, fmt.Errorf("no step %q to put it after", after)
}

func withoutStep(steps []StepDef, id string) []StepDef {
	out := steps[:0:0]
	for _, s := range steps {
		if s.ID != id {
			out = append(out, s)
		}
	}
	return out
}

func defLabel(s StepDef) string {
	if s.Title != "" {
		return s.Title
	}
	return s.ID
}

func summarize(said []string) string {
	if len(said) == 0 {
		return "no change"
	}
	s := strings.Join(said, ", ")
	if len(said) > 3 {
		s = strings.Join(said[:3], ", ") + fmt.Sprintf(" and %d more changes", len(said)-3)
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func removeArg(args []Arg, name string) []Arg {
	out := args[:0:0]
	for _, a := range args {
		if a.Name != name {
			out = append(out, a)
		}
	}
	return out
}

func without(list []string, s string) []string {
	out := list[:0:0]
	for _, x := range list {
		if x != s {
			out = append(out, x)
		}
	}
	return out
}

func sorted(s []string) []string {
	out := append([]string{}, s...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// FlowSteps are the flow steps a pipeline runs through Lib: a legacy
// pipeline's STEPS, or each flow step a definition's scripts run, in the
// order the steps are listed. A step whose script is other Starlark has
// none.
func (b Bundle) FlowSteps() []*Step {
	if !b.IsDefinition() {
		fl, err := ReadFlow([]byte(b[FileName]))
		if err != nil {
			return nil
		}
		return fl.Steps
	}
	d, err := b.Definition()
	if err != nil {
		return nil
	}
	var out []*Step
	for _, s := range d.Steps {
		if fs, ok := ScriptStep(s.Carrier.Script, b[s.Carrier.Script]); ok {
			out = append(out, fs)
		}
	}
	return out
}

// Needs is requires with every capability the steps call added, in the
// order they are first used. Read steps are left out: the host reads
// inputs itself.
func Needs(steps []*Step, requires []string) []string {
	out := append([]string{}, requires...)
	Walk(steps, func(s *Step, _ *Step) {
		if c := s.Calls(); c != "" && CheckRef(c) == nil && !contains(out, c) {
			out = append(out, c)
		}
	})
	return out
}
