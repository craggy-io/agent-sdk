package flow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Env is what validation checks a pipeline against: the host it will run
// in.
type Env struct {
	// Host names the host in problems: "requires x@1, which <Host> doesn't
	// offer".
	Host string
	// Served reports a capability ref the host serves to pipelines.
	Served func(ref string) bool
	// Forbid are capability namespaces, such as "studio.", that a pipeline
	// may never name in any .star file, outside comments.
	Forbid []string
	// Model reports an allowed model and its output-token cap.
	Model func(id string) (maxOutput int, ok bool)
	// Dataset reports a craggy-data dataset that exists.
	Dataset func(name string) bool
	// SourceOnly checks pipeline.star alone, as an editor holding only
	// the source does: the files a step names are not looked for.
	SourceOnly bool
	// Values is a host that gives a run value inputs (flow.param).
	Values bool
	// Agent reports an installed agent an agent step may name; a host
	// without it takes none.
	Agent func(id string) bool
	// Workflow reports an installed workflow a workflow step may run.
	Workflow func(name string) bool
	// Capability reports a capability a capability step may call; nil
	// takes any well-formed reference.
	Capability func(ref string) bool
	// Flow reports a flow a flow step may call; nil takes any well-formed
	// reference.
	Flow func(ref string) bool
	// Runs are the step kinds the host runs (RunScript, RunCapability,
	// RunAgent, RunWorkflow, RunFlow); nil takes every kind.
	Runs []string
}

// Problem is one thing wrong with a pipeline. Validation is free and runs on
// every save.
type Problem struct {
	File    string `json:"file"`
	Step    string `json:"step,omitempty"`
	Message string `json:"message"`
}

func (p Problem) Error() string {
	if p.Step != "" {
		return fmt.Sprintf("%s: step %s: %s", p.File, p.Step, p.Message)
	}
	return p.File + ": " + p.Message
}

// Validate checks a bundle: it parses, names only served capabilities and
// existing datasets, its steps are complete, their files exist, their
// schemas compile and their models are allowed. A definition is checked
// as pipeline.yaml and each step's script: every source a step takes
// names an input or a step, the steps don't need each other in a cycle,
// each script defines run(ctx), and the flow steps a script runs are
// checked over what its step takes.
func Validate(b Bundle, env Env) []Problem {
	v := &validator{b: b, env: env, host: env.Host}
	if v.host == "" {
		v.host = "this host"
	}
	forbid := make([]*regexp.Regexp, len(env.Forbid))
	for i, ns := range env.Forbid {
		forbid[i] = regexp.MustCompile(`(^|[^A-Za-z0-9_.])` + regexp.QuoteMeta(ns) + `[a-z]`)
	}
	for _, p := range b.Paths() {
		if err := CheckPath(p); err != nil {
			v.add(p, "", "%v", err)
		}
		if !strings.HasSuffix(p, ".star") {
			continue
		}
		if msg := compileProblem(p, b[p]); msg != "" {
			v.add(p, "", "%s", msg)
		}
		code := stripComments(b[p])
		for i, re := range forbid {
			if re.MatchString(code) {
				v.add(p, "", "a pipeline can't call %s* capabilities here", env.Forbid[i])
			}
		}
	}
	if b.IsDefinition() {
		v.definition()
		return v.out
	}
	src, ok := b[FileName]
	if !ok {
		v.add(DefinitionFile, "", "missing")
		return v.out
	}
	h, err := ReadHeader([]byte(src))
	if err != nil {
		v.add(FileName, "", "%v", err)
		return v.out
	}
	v.header(FileName, h)
	fl, err := ReadFlow([]byte(src))
	if err != nil {
		v.add(FileName, "", "%v", err)
		return v.out
	}
	if !fl.HasSteps() {
		return v.out // a hand-written run(): one Code step, checked when it runs
	}
	fnOK := func(r Ref) bool { return fl.Functions[string(r)] != "" }
	v.steps(FileName, h, fl.Steps, map[string]bool{}, false, fnOK, "fn must name a function defined in pipeline.star")
	v.datasets(FileName, fl.Steps)
	return v.out
}

type validator struct {
	b        Bundle
	env      Env
	host     string
	out      []Problem
	required map[string]bool
	ids      map[string]bool
}

func (v *validator) add(file, step, format string, args ...any) {
	v.out = append(v.out, Problem{File: file, Step: step, Message: fmt.Sprintf(format, args...)})
}

func (v *validator) header(file string, h Header) {
	if strings.TrimSpace(h.Title) == "" {
		v.add(file, "", "the pipeline needs a title")
	}
	v.required = map[string]bool{}
	for _, r := range h.Requires {
		v.required[r] = true
		if v.env.Served != nil && !v.env.Served(r) {
			v.add(file, "", "requires %s, which %s doesn't offer", r, v.host)
		}
	}
	for _, name := range h.InputOrder {
		in := h.Inputs[name]
		if in.IsValue() {
			if !v.env.Values {
				v.add(file, "", "input %s is a value (flow.param), which %s doesn't give a run", name, v.host)
			}
			continue
		}
		if v.env.Dataset != nil && !v.env.Dataset(in.Dataset) {
			v.add(file, "", "input %s reads %s, which craggy-data doesn't have", name, in.Dataset)
		}
	}
}

// definition checks pipeline.yaml and the steps' scripts.
func (v *validator) definition() {
	if _, both := v.b[FileName]; both {
		v.add(FileName, "", "a pipeline written as %s has no %s: remove it", DefinitionFile, FileName)
	}
	d, err := v.b.Definition()
	if err != nil {
		v.add(DefinitionFile, "", "%v", err)
		return
	}
	h := d.Header()
	v.header(DefinitionFile, h)
	ids := map[string]bool{}
	for _, s := range d.Steps {
		if !stepIDPattern.MatchString(s.ID) || s.ID == "input" {
			v.add(DefinitionFile, s.ID, "a step id is a letter or _ then letters, digits, _ or -, and not \"input\"")
		}
		if ids[s.ID] {
			v.add(DefinitionFile, s.ID, "another step has this id")
		}
		ids[s.ID] = true
	}
	wired := true
	for _, s := range d.Steps {
		for _, name := range orderOf(s.InputOrder, s.Inputs) {
			if !nameRE.MatchString(name) {
				v.add(DefinitionFile, s.ID, "%q can't name what a step takes: a letter or _ then letters, digits or _", name)
			}
			src, err := ReadSource(s.Inputs[name])
			switch {
			case err != nil:
				v.add(DefinitionFile, s.ID, "%s: %v", name, err)
				wired = false
			case src.Item:
				// checked with forEach (control)
			case src.Input != "":
				if _, ok := h.Inputs[src.Input]; !ok {
					v.add(DefinitionFile, s.ID, "takes %s from input %s, which the flow doesn't declare", name, src.Input)
				}
			case src.Step == s.ID:
				v.add(DefinitionFile, s.ID, "takes %s from its own output", name)
				wired = false
			case !ids[src.Step]:
				v.add(DefinitionFile, s.ID, "takes %s from %s, which isn't a step", name, src.Step)
				wired = false
			}
		}
		for _, a := range s.After {
			if !ids[a] || a == s.ID {
				v.add(DefinitionFile, s.ID, "runs after %s, which isn't another step", a)
				wired = false
			}
		}
	}
	if wired {
		if _, err := d.Order(); err != nil {
			v.add(DefinitionFile, "", "%v", err)
		}
	}
	v.control(d, ids)
	var flowSteps []*Step
	for _, s := range d.Steps {
		if s.Kind() != RunScript {
			continue
		}
		if err := checkScriptPath(s.Carrier.Script); err != nil {
			v.add(DefinitionFile, s.ID, "%v", err)
			continue
		}
		text, ok := v.b[s.Carrier.Script]
		if !ok {
			if !v.env.SourceOnly {
				v.add(DefinitionFile, s.ID, "its script %s doesn't exist", s.Carrier.Script)
			}
			continue
		}
		hasRun, names, err := scriptNames(s.Carrier.Script, text)
		if err != nil {
			v.add(s.Carrier.Script, s.ID, "%v", err)
			continue
		}
		if !hasRun {
			v.add(s.Carrier.Script, s.ID, "a step's script defines run(ctx), which does its work and returns its output")
		}
		for _, c := range ScriptCalls(s.Carrier.Script, text) {
			if !v.required[c] {
				v.add(s.Carrier.Script, s.ID, "calls %s: add it to requires", c)
				v.required[c] = true
			}
		}
		fs, ok := ScriptStep(s.Carrier.Script, text)
		if !ok {
			continue
		}
		taken := map[string]bool{}
		for name := range s.Inputs {
			taken[name] = true
		}
		fnOK := func(r Ref) bool { return names[string(r)] }
		v.steps(s.Carrier.Script, h, []*Step{fs}, taken, false, fnOK, "fn must name a function the script defines or loads")
		flowSteps = append(flowSteps, fs)
	}
	v.datasets(DefinitionFile, flowSteps)
}

var (
	capRefRE  = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*)+(@[1-9][0-9]*)?$`)
	flowRefRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9-]*(@[A-Za-z0-9:._-]+)?$`)
	wfNameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	stationRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9-]{0,62}(@[A-Za-z0-9:._-]+)?$`)
	typeRE    = regexp.MustCompile(`^[a-z][a-zA-Z0-9_-]*(\.[a-zA-Z0-9_-]+)*(@[1-9][0-9]*)?$`)
	elses     = []string{"wait", "skip", "fail", "ask"}
)

// control checks what a flow says beyond a pipeline's: what runs each
// step, what it repeats over, its when and gates, and the flow's outputs.
func (v *validator) control(d *Definition, ids map[string]bool) {
	f := DefinitionFile
	for _, s := range d.Steps {
		set := 0
		for _, x := range []string{s.Carrier.Script, s.Carrier.Capability, s.Carrier.Workflow, s.Carrier.Flow} {
			if x != "" {
				set++
			}
		}
		if s.Carrier.Agent != "" || s.Carrier.Goal != "" {
			set++
		}
		if s.Carrier.Station != "" {
			set++
		}
		switch {
		case set == 0:
			v.add(f, s.ID, "says its carrier: a script, a capability, an agent's goal, a workflow, a flow or a station")
			continue
		case set > 1:
			v.add(f, s.ID, "has one carrier: script, capability, agent (with its goal), workflow, flow or station")
			continue
		}
		if (len(s.Carrier.Guidance) > 0 || len(s.Carrier.Output) > 0) && s.Kind() != RunAgent {
			v.add(f, s.ID, "guidance and output are an agent carrier's")
		}
		for _, t := range append(append([]string{}, s.Accepts...), s.Emits...) {
			if !typeRE.MatchString(t) {
				v.add(f, s.ID, "%q is not a type", t)
			}
		}
		for _, r := range s.Requires {
			if !capRefRE.MatchString(r) {
				v.add(f, s.ID, "requires %q, which is not a capability", r)
			}
		}
		kind := s.Kind()
		if v.env.Runs != nil && !contains(v.env.Runs, kind) {
			v.add(f, s.ID, "is a %s step, which %s doesn't run", kind, v.host)
		}
		switch kind {
		case RunCapability:
			if !capRefRE.MatchString(s.Carrier.Capability) {
				v.add(f, s.ID, "%q is not a capability: <namespace>.<name>[@<version>]", s.Carrier.Capability)
			} else if v.env.Capability != nil && !v.env.Capability(s.Carrier.Capability) {
				v.add(f, s.ID, "calls %s, which %s doesn't offer", s.Carrier.Capability, v.host)
			}
		case RunWorkflow:
			if !wfNameRE.MatchString(s.Carrier.Workflow) {
				v.add(f, s.ID, "%q is not a workflow's name", s.Carrier.Workflow)
			} else if v.env.Workflow != nil && !v.env.Workflow(s.Carrier.Workflow) {
				v.add(f, s.ID, "runs the workflow %s, which isn't installed", s.Carrier.Workflow)
			}
		case RunFlow:
			if !flowRefRE.MatchString(s.Carrier.Flow) {
				v.add(f, s.ID, "%q is not a flow: <bundle>/<id>, pinned with @<digest>", s.Carrier.Flow)
			} else if v.env.Flow != nil && !v.env.Flow(s.Carrier.Flow) {
				v.add(f, s.ID, "calls the flow %s, which isn't installed", s.Carrier.Flow)
			}
		case RunStation:
			if !stationRE.MatchString(s.Carrier.Station) {
				v.add(f, s.ID, "%q is not a station: <station>, <bundle>/<station> or lab/<name>", s.Carrier.Station)
			}
		case RunAgent:
			if strings.TrimSpace(s.Carrier.Goal) == "" {
				v.add(f, s.ID, "an agent step says its goal")
			}
			if s.Carrier.Agent != "" && v.env.Agent != nil && !v.env.Agent(s.Carrier.Agent) {
				v.add(f, s.ID, "names the agent %s, which isn't installed", s.Carrier.Agent)
			}
		}
		if s.Follows != "" && (!ids[s.Follows] || s.Follows == s.ID) {
			v.add(f, s.ID, "follows %s, which isn't another step", s.Follows)
		}
		if s.Follows != "" && (s.Each != nil || s.ForEach != "") {
			v.add(f, s.ID, "a step that repeats runs on what its forEach names: give it no follows")
		}
		if s.Each != nil {
			e := s.Each
			switch {
			case s.ForEach != "":
				v.add(f, s.ID, "forEach is a list or what the lab holds, not both")
			case e.From == "" || !ids[e.From] || e.From == s.ID:
				v.add(f, s.ID, "a forEach over the lab says the step before it whose work it repeats over (from)")
			case (e.Type == "") == (e.Rows == ""):
				v.add(f, s.ID, "a forEach over the lab is the artifacts of a type, or the rows of the tables of a type: one of type or rows")
			case e.Type != "" && (len(e.Where) > 0 || e.Key != ""):
				v.add(f, s.ID, "where and key are for rows")
			case !typeRE.MatchString(e.Type + e.Rows):
				v.add(f, s.ID, "%q is not a type", e.Type+e.Rows)
			}
		}
		if s.ForEach != "" {
			src, err := ReadSource(s.ForEach)
			switch {
			case err != nil:
				v.add(f, s.ID, "forEach: %v", err)
			case src.Item:
				v.add(f, s.ID, "forEach names a list: input.<name>, <step> or <step>.<field>")
			case src.Input != "":
				if _, ok := d.Inputs[src.Input]; !ok {
					v.add(f, s.ID, "repeats over input %s, which the flow doesn't declare", src.Input)
				}
			case src.Step == s.ID || !ids[src.Step]:
				v.add(f, s.ID, "repeats over %s, which isn't another step", src.Step)
			}
		} else {
			if s.Key != "" {
				v.add(f, s.ID, "key names what an item of a repeating step is called: give its forEach")
			}
			if s.Each == nil {
				for _, name := range orderOf(s.InputOrder, s.Inputs) {
					if src, err := ReadSource(s.Inputs[name]); err == nil && src.Item {
						v.add(f, s.ID, "takes %s from the item, and runs on none: give its forEach", name)
					}
				}
			}
		}
		if s.Else != "" && !contains(elses, s.Else) {
			v.add(f, s.ID, "else is wait, skip, fail or ask, not %q", s.Else)
		}
		if s.Else != "" && s.When == nil {
			v.add(f, s.ID, "else says what happens when its when doesn't hold: give its when")
		}
		for i, g := range s.Gates {
			at := fmt.Sprintf("gate %d", i+1)
			if g.At != BeforeStart && g.At != BeforeDone {
				v.add(f, s.ID, "%s: at is before-start or before-done, not %q", at, g.At)
			}
			if g.When == nil {
				v.add(f, s.ID, "%s says when it holds", at)
			}
			if g.Else != "" && !contains(elses, g.Else) {
				v.add(f, s.ID, "%s: else is wait, skip, fail or ask, not %q", at, g.Else)
			}
			if g.Retries < 0 || g.Retries > 10 {
				v.add(f, s.ID, "%s: retries is 0 to 10", at)
			}
			if g.Expires < 0 {
				v.add(f, s.ID, "%s: expires is minutes above 0", at)
			}
		}
		if err := checkLimits(s.Limits, "usd", "minutes"); err != nil {
			v.add(f, s.ID, "%v", err)
		}
	}
	if err := checkLimits(d.Limits, "usd", "minutes", "calls"); err != nil {
		v.add(f, "", "%v", err)
	}
	for _, t := range d.Takes {
		if !typeRE.MatchString(t) {
			v.add(f, "", "takes %q, which is not a type", t)
		}
	}
	for _, name := range orderOf(d.OutputOrder, d.Outputs) {
		if !nameRE.MatchString(name) {
			v.add(f, "", "%q can't name an output: a letter or _ then letters, digits or _", name)
		}
		src, err := ReadSource(d.Outputs[name])
		switch {
		case err != nil:
			v.add(f, "", "output %s: %v", name, err)
		case src.Step == "" || !ids[src.Step]:
			v.add(f, "", "output %s comes from a step: <step> or <step>.<field>", name)
		}
	}
}

func checkLimits(l map[string]any, holds ...string) error {
	for k, x := range l {
		if !contains(holds, k) {
			return fmt.Errorf("limits are %s, not %s", strings.Join(holds, ", "), k)
		}
		n, ok := x.(float64)
		if i, isInt := x.(int64); isInt {
			n, ok = float64(i), true
		}
		if !ok || n <= 0 {
			return fmt.Errorf("a limit's %s is a number above 0", k)
		}
	}
	return nil
}

// steps checks flow steps in file over the variables vars: a legacy
// pipeline.star's STEPS, or the flow step a step's script runs over what
// that step takes.
func (v *validator) steps(file string, h Header, steps []*Step, vars map[string]bool, inLoop bool, fnOK func(Ref) bool, fnMsg string) {
	if v.ids == nil {
		v.ids = map[string]bool{}
	}
	legacy := file == FileName
	b, env, add := v.b, v.env, v.add
	for _, s := range steps {
		id := s.ID()
		if v.ids[id] && legacy {
			add(file, id, "another step has this id")
		}
		v.ids[id] = true
		k, _ := KindOf(s.Kind)
		for _, p := range k.Params {
			val, has := s.Get(p.Name)
			if p.Required && !has {
				add(file, id, "needs %s", strings.ToLower(p.Label))
				continue
			}
			if !has {
				continue
			}
			str, _ := val.(string)
			switch p.Type {
			case "var":
				if p.Name == "out" || str == "" {
					break
				}
				root, _, _ := strings.Cut(str, ".")
				if !vars[root] {
					if legacy {
						add(file, id, "reads %s, which no earlier step makes", str)
					} else {
						add(file, id, "reads %s, which its step doesn't take", str)
					}
				}
			case "file":
				if str == "" || env.SourceOnly {
					break
				}
				text, ok := b[str]
				if !ok {
					add(file, id, "%s doesn't exist", str)
					break
				}
				if p.Name == "schema_file" {
					var header struct {
						Type        string
						Collections []struct{ Name, Key string }
					}
					if err := json.Unmarshal([]byte(text), &header); err != nil {
						add(str, id, "invalid content schema: %v", err)
					} else {
						found := 0
						for _, c := range header.Collections {
							if c.Name == s.String("collection") {
								found++
								if c.Key == "" || (s.String("key") != "" && s.String("key") != c.Key) {
									add(str, id, "collection key differs from its schema")
								}
							}
						}
						if found != 1 || !datasetTypeRef.MatchString(header.Type) || (s.String("type") != "" && s.String("type") != header.Type) {
							add(str, id, "dataset type or collection differs from its schema")
						}
					}
				}
				if p.Name == "schema" {
					if err := compileSchema(text); err != nil {
						add(str, id, "the schema doesn't compile: %v", err)
					}
				}
			case "model":
				if env.Model != nil {
					if _, ok := env.Model(str); !ok {
						add(file, id, "model %s isn't offered", str)
					}
				}
			case "op":
				if !contains(Ops, str) {
					add(file, id, "unknown test %q", str)
				}
			case "choice":
				if !contains(p.Options, str) {
					add(file, id, "%s is %q; it must be one of %s", p.Name, str, strings.Join(p.Options, ", "))
				}
			case "fn":
				if r, ok := val.(Ref); !ok || !fnOK(r) {
					add(file, id, "%s", fnMsg)
				}
			case "capability":
				if err := CheckRef(str); err != nil {
					add(file, id, "%v", err)
				}
			case "agent":
				if str == "" {
					break
				}
				if env.Agent == nil {
					add(file, id, "%s runs only agents made for the step, not installed ones", v.host)
				} else if !env.Agent(str) {
					add(file, id, "no installed agent %s", str)
				}
			case "workflow":
				if env.Workflow != nil && !env.Workflow(str) {
					add(file, id, "no installed workflow %s", str)
				}
			case "binds":
				binds, ok := val.(map[string]any)
				if !ok {
					add(file, id, "bind must be a dict of argument names to variables")
					break
				}
				for _, name := range sortedKeys(binds) {
					ref, _ := binds[name].(string)
					root, _, _ := strings.Cut(ref, ".")
					if ref == "" || !vars[root] {
						add(file, id, "binds %s to %q, which no earlier step makes", name, ref)
					}
				}
			}
		}
		if s.Kind == "read" {
			if _, ok := h.Inputs[s.String("input")]; !ok {
				add(file, id, "no input named %s", s.String("input"))
			} else if !legacy && !vars[s.String("input")] {
				add(file, id, "reads input %s, which its step doesn't take", s.String("input"))
			}
		}
		if s.Kind == "decide" {
			for _, msg := range decideProblems(s) {
				add(file, id, "%s", msg)
			}
		}
		if s.Kind == Dataset {
			if inLoop {
				add(file, id, "save as dataset outside a For each: one collection for the run, over the gathered items")
			}
			for _, msg := range datasetProblems(s) {
				add(file, id, "%s", msg)
			}
		}
		if s.Kind == "ask" && env.Model != nil {
			if limit, ok := env.Model(s.String("model")); ok {
				if n, _ := s.Get("max_tokens"); n != nil {
					if mt, _ := n.(int64); mt > int64(limit) {
						add(file, id, "max_tokens %d is over %s's cap of %d", mt, s.String("model"), limit)
					}
				}
			}
		}
		if c := s.Calls(); legacy && c != "" && CheckRef(c) == nil && !v.required[c] {
			add(file, id, "%s steps call %s: add it to requires", k.Label, c)
		}
		if s.Kind == Call {
			if args, ok := s.Get("args"); ok && args != nil {
				if _, isDict := args.(map[string]any); !isDict {
					add(file, id, "args must be a dict of argument names to values")
				}
			}
		}
		if s.Kind == "for_each" {
			child := make(map[string]bool, len(vars)+1)
			for name := range vars {
				child[name] = true
			}
			child[s.String("item")] = true
			v.steps(file, h, s.Steps(), child, true, fnOK, fnMsg)
			for _, name := range loopOutputs(s.Steps()) {
				vars[name] = true
			}
		}
		if o := s.Output(); o != "" {
			vars[o] = true
		}
	}
}

// datasets checks that the dataset steps save each collection once, under
// one type with one title.
func (v *validator) datasets(file string, steps []*Step) {
	seenColl := map[string]string{}
	dsType, dsTitle := "", ""
	var all []*Step
	Walk(steps, func(s *Step, _ *Step) {
		if s.Kind == Dataset {
			all = append(all, s)
		}
	})
	for _, s := range all {
		if other, dup := seenColl[s.String("collection")]; dup {
			v.add(file, s.ID(), "collection %q is also saved by step %s", s.String("collection"), other)
		}
		seenColl[s.String("collection")] = s.ID()
		if t := s.String("type"); t != "" {
			if dsType == "" {
				dsType = t
			} else if t != dsType {
				v.add(file, s.ID(), "type %q, but another dataset step names %q: one dataset has one type", t, dsType)
			}
		}
		if title := s.String("type_title"); title != "" {
			if dsTitle == "" {
				dsTitle = title
			} else if title != dsTitle {
				v.add(file, s.ID(), "type title %q, but another dataset step titles the type %q: one dataset type has one title", title, dsTitle)
			}
		}
	}
}

func compileSchema(text string) error {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		return err
	}
	_, err := s.Resolve(nil)
	return err
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// stripComments drops # comments and docstrings so a mention of a forbidden
// namespace in prose isn't a call.
func stripComments(src string) string {
	var b strings.Builder
	inTriple := false
	for _, line := range strings.Split(src, "\n") {
		if strings.Count(line, `"""`)%2 == 1 {
			inTriple = !inTriple
			continue
		}
		if inTriple {
			continue
		}
		if i := strings.Index(line, "#"); i >= 0 {
			line = line[:i]
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

// decideProblems are what a decide step asks that core.models.decide
// would refuse: options for a kind that picks from them, and none for
// one that doesn't; a score range whose low end isn't below its high.
func decideProblems(s *Step) []string {
	var out []string
	var options []string
	for _, o := range strings.Split(s.String("options"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			options = append(options, o)
		}
	}
	kind := s.String("decision")
	if kind == "" {
		kind = Decisions[0]
	}
	switch kind {
	case "choice", "rank":
		if len(options) < 2 {
			out = append(out, fmt.Sprintf("a %s decision needs at least two options, comma-separated", kind))
		}
	case "choices":
		if len(options) == 0 {
			out = append(out, "a choices decision needs options, comma-separated")
		}
	default:
		if len(options) > 0 {
			out = append(out, fmt.Sprintf("a %s decision takes no options", kind))
		}
	}
	if kind == "score" {
		lo, _ := s.Get("min")
		hi, _ := s.Get("max")
		if l, h, ok := numbers(lo, hi); ok && !(l < h) {
			out = append(out, fmt.Sprintf("the lowest score %v isn't below the highest %v", lo, hi))
		}
	}
	return out
}

// numbers reads two step values as numbers.
func numbers(a, b any) (float64, float64, bool) {
	num := func(v any) (float64, bool) {
		switch n := v.(type) {
		case int64:
			return float64(n), true
		case float64:
			return n, true
		}
		return 0, false
	}
	x, ok1 := num(a)
	y, ok2 := num(b)
	return x, y, ok1 && ok2
}

// jsonSpellings are JSON's words for Starlark's True, False and None: the
// one kind of undefined name a check can find without knowing every name the
// host predeclares for a script.
var jsonSpellings = map[string]string{"true": "True", "false": "False", "null": "None"}

// compileProblem is what keeps the Starlark file text from loading: a syntax
// error, or JSON's true, false or null used as a name. "" when it parses.
func compileProblem(path, text string) string {
	opts := &syntax.FileOptions{Set: true, While: true, TopLevelControl: true, GlobalReassign: true, Recursion: true}
	f, err := opts.Parse(path, text, 0)
	if err != nil {
		return err.Error()
	}
	err = resolve.File(f, func(name string) bool { return jsonSpellings[name] == "" }, starlark.Universe.Has)
	if errs, ok := err.(resolve.ErrorList); ok && len(errs) > 0 {
		e := errs[0]
		for word, want := range jsonSpellings {
			if strings.HasSuffix(e.Msg, "undefined: "+word) {
				return fmt.Sprintf("%s: %s (Starlark spells it %s)", e.Pos, e.Msg, want)
			}
		}
		return fmt.Sprintf("%s: %s", e.Pos, e.Msg)
	}
	return ""
}
