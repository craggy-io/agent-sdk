package flow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/craggy-io/foundation-kit/taxonomy"
	"github.com/craggy-io/graph-services/codec"
	"github.com/craggy-io/graph-services/ir"
	"github.com/craggy-io/graph-services/validate"
	"github.com/google/jsonschema-go/jsonschema"
	"go.starlark.net/resolve"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"
)

// Env is what validation checks a flow against: the host it will run in.
type Env struct {
	Host       string
	Served     func(ref string) bool
	Forbid     []string
	Model      func(id string) (maxOutput int, ok bool)
	Dataset    func(name string) bool
	SourceOnly bool
	Values     bool
	Agent      func(id string) bool
	Workflow   func(name string) bool
	Capability func(ref string) bool
	Flow       func(ref string) bool
	Runs       []string
	Taxonomy   *taxonomy.Taxonomy
	Archetypes map[string]*ir.Archetype
	ResolveRef func(ref string) (*ir.Node, bool)
}

// Problem is one thing wrong with a flow.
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

// Validate checks a bundle against graph-services/validate and host Env rules:
// bundle paths, .star syntax & forbidden namespaces, canonical core.flow@1
// IR, wiring, carriers, step scripts, and datasets.
func Validate(b Bundle, env Env) []Problem {
	v := &validator{b: b, env: env, host: env.Host, required: map[string]bool{}}
	if v.host == "" {
		v.host = "this host"
	}
	v.checkFiles()
	if !b.IsDefinition() {
		v.add(DefinitionFile, "", "missing")
		return v.out
	}
	v.definition()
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

func (v *validator) checkFiles() {
	forbid := make([]*regexp.Regexp, len(v.env.Forbid))
	for i, ns := range v.env.Forbid {
		forbid[i] = regexp.MustCompile(`(^|[^A-Za-z0-9_.])` + regexp.QuoteMeta(ns) + `[a-z]`)
	}
	for _, p := range v.b.Paths() {
		if err := CheckPath(p); err != nil {
			v.add(p, "", "%v", err)
		}
		if !strings.HasSuffix(p, ".star") {
			continue
		}
		if msg := compileProblem(p, v.b[p]); msg != "" {
			v.add(p, "", "%s", msg)
		}
		code := stripComments(v.b[p])
		for i, re := range forbid {
			if re.MatchString(code) {
				v.add(p, "", "a flow can't call %s* capabilities here", v.env.Forbid[i])
			}
		}
	}
}

func (v *validator) definition() {
	if _, both := v.b[FileName]; both {
		v.add(FileName, "", "a flow written as %s has no %s: remove it", DefinitionFile, FileName)
	}
	n, err := v.b.Definition()
	if err != nil {
		v.add(DefinitionFile, "", "%v", err)
		return
	}
	v.runGraphValidation(n)
	v.header(DefinitionFile, HeaderFromNode(n))

	var flowSteps []*Step
	for _, cid := range n.ChildOrder() {
		c := n.Body.Nodes[cid]
		v.checkChildNode(n, cid, c, &flowSteps)
	}
	v.datasets(DefinitionFile, flowSteps)
}

func (v *validator) runGraphValidation(n *ir.Node) {
	checkNode := n
	if checkNode.ID == "" {
		cp := n.Clone()
		cp.ID = "flow"
		checkNode = cp
	}
	archs := v.env.Archetypes
	if archs == nil {
		archs = codec.BuiltinArchetypes()
	}
	diags := validate.Node(checkNode, validate.Options{
		Taxonomy:   v.env.Taxonomy,
		Archetypes: archs,
		ResolveRef: v.env.ResolveRef,
	})
	for _, d := range diags {
		v.add(DefinitionFile, stepFromDiagPath(d.Path), "%s", d.String())
	}
}

func stepFromDiagPath(path string) string {
	rest, ok := strings.CutPrefix(path, "body.nodes.")
	if !ok {
		return ""
	}
	cid, _, _ := strings.Cut(rest, ".")
	return cid
}

func (v *validator) header(file string, h Header) {
	if strings.TrimSpace(h.Title) == "" {
		v.add(file, "", "the flow needs a title")
	}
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
				v.add(file, "", "input %s is a value, which %s doesn't give a run", name, v.host)
			}
			continue
		}
		if collection, ok := in.Previous(); ok {
			if !collectionName.MatchString(collection) {
				v.add(file, "", "input %s reads %s: a previous pack's collection is a lower-case letter, then letters, digits or _", name, in.Dataset)
			} else if in.PreviousAt() < 0 {
				v.add(file, "", "input %s reads %s: after the @ comes a pack's number, a whole number from 1", name, in.Dataset)
			}
			continue
		}
		if v.env.Dataset != nil && !v.env.Dataset(in.Dataset) {
			v.add(file, "", "input %s reads %s, which craggy-data doesn't have", name, in.Dataset)
		}
	}
}

var (
	capRefRE  = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*)+(@[1-9][0-9]*)?$`)
	flowRefRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9-]*(@[A-Za-z0-9:._-]+)?$`)
	wfNameRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)
	stationRE = regexp.MustCompile(`^([a-z0-9][a-z0-9._-]*/)?[a-z0-9][a-z0-9-]{0,62}(@[A-Za-z0-9:._-]+)?$`)
)

func (v *validator) checkChildNode(parent *ir.Node, cid string, c ir.ChildNode, flowSteps *[]*Step) {
	if !stepIDPattern.MatchString(cid) || cid == "input" {
		v.add(DefinitionFile, cid, "a node id is a letter or _ then letters, digits, _ or -, and not \"input\"")
	}
	if c.Inline == nil {
		return
	}
	for _, r := range c.Inline.Requires {
		v.required[r] = true
		if v.env.Served != nil && !v.env.Served(r) {
			v.add(DefinitionFile, cid, "requires %s, which %s doesn't offer", r, v.host)
		}
	}
	if c.Inline.Body.Kind == ir.BodyGraph {
		for _, subID := range c.Inline.ChildOrder() {
			v.checkChildNode(c.Inline, subID, c.Inline.Body.Nodes[subID], flowSteps)
		}
		return
	}
	if c.Inline.Body.Kind != ir.BodyLeaf || c.Inline.Body.Carrier == nil {
		return
	}
	v.checkCarrier(parent, cid, c, flowSteps)
}

func (v *validator) checkCarrier(parent *ir.Node, cid string, c ir.ChildNode, flowSteps *[]*Step) {
	car := c.Inline.Body.Carrier
	if v.env.Runs != nil && !contains(v.env.Runs, car.Kind) {
		v.add(DefinitionFile, cid, "is a %s node, which %s doesn't run", car.Kind, v.host)
	}
	switch car.Kind {
	case RunScript:
		v.checkScriptCarrier(parent, cid, c, car.Ref, flowSteps)
	case RunCapability:
		if !capRefRE.MatchString(car.Ref) {
			v.add(DefinitionFile, cid, "%q is not a capability: <namespace>.<name>[@<version>]", car.Ref)
		} else if v.env.Capability != nil && !v.env.Capability(car.Ref) {
			v.add(DefinitionFile, cid, "calls %s, which %s doesn't offer", car.Ref, v.host)
		}
	case RunWorkflow:
		if !wfNameRE.MatchString(car.Ref) {
			v.add(DefinitionFile, cid, "%q is not a workflow's name", car.Ref)
		} else if v.env.Workflow != nil && !v.env.Workflow(car.Ref) {
			v.add(DefinitionFile, cid, "runs the workflow %s, which isn't installed", car.Ref)
		}
	case RunFlow:
		if !flowRefRE.MatchString(car.Ref) {
			v.add(DefinitionFile, cid, "%q is not a flow: <bundle>/<id>, pinned with @<digest>", car.Ref)
		} else if v.env.Flow != nil && !v.env.Flow(car.Ref) {
			v.add(DefinitionFile, cid, "calls the flow %s, which isn't installed", car.Ref)
		}
	case RunStation:
		if !stationRE.MatchString(car.Ref) {
			v.add(DefinitionFile, cid, "%q is not a station: <station>, <bundle>/<station> or lab/<name>", car.Ref)
		}
	case RunAgent:
		if strings.TrimSpace(car.Goal) == "" && strings.TrimSpace(car.Ref) == "" {
			v.add(DefinitionFile, cid, "an agent node says its goal or agent ref")
		}
		if car.Ref != "" && v.env.Agent != nil && !v.env.Agent(car.Ref) {
			v.add(DefinitionFile, cid, "names the agent %s, which isn't installed", car.Ref)
		}
	}
}

func (v *validator) checkScriptCarrier(parent *ir.Node, cid string, c ir.ChildNode, scriptPath string, flowSteps *[]*Step) {
	if err := checkScriptPath(scriptPath); err != nil {
		v.add(DefinitionFile, cid, "%v", err)
		return
	}
	text, ok := v.b[scriptPath]
	if !ok {
		if !v.env.SourceOnly {
			v.add(DefinitionFile, cid, "its script %s doesn't exist", scriptPath)
		}
		return
	}
	hasRun, names, err := scriptNames(scriptPath, text)
	if err != nil {
		v.add(scriptPath, cid, "%v", err)
		return
	}
	if !hasRun {
		v.add(scriptPath, cid, "a node's script defines run(ctx), which does its work and returns its output")
	}
	for _, callRef := range ScriptCalls(scriptPath, text) {
		if !v.required[callRef] {
			v.add(scriptPath, cid, "calls %s: add it to requires", callRef)
			v.required[callRef] = true
		}
	}
	fs, ok := ScriptStep(scriptPath, text)
	if !ok {
		return
	}
	taken := map[string]bool{}
	for _, p := range c.Inline.Ports.In {
		taken[p.Name] = true
	}
	for _, e := range parent.Body.Edges {
		if toEp, ok := ir.ParseEndpoint(e.To); ok && toEp.Node == cid && toEp.Direction == "in" {
			taken[toEp.Port] = true
		}
	}
	h := HeaderFromNode(parent)
	fnOK := func(r Ref) bool { return names[string(r)] }
	v.steps(scriptPath, h, []*Step{fs}, taken, false, fnOK, "fn must name a function the script defines or loads")
	*flowSteps = append(*flowSteps, fs)
}

func checkScriptPath(p string) error {
	if err := CheckPath(p); err != nil {
		return err
	}
	if !strings.HasSuffix(p, ".star") || p == FileName {
		return fmt.Errorf("a node's script is a .star file other than %s", FileName)
	}
	return nil
}

// steps checks flow steps inside a step script over the input variables vars.
func (v *validator) steps(file string, h Header, steps []*Step, vars map[string]bool, inLoop bool, fnOK func(Ref) bool, fnMsg string) {
	if v.ids == nil {
		v.ids = map[string]bool{}
	}
	for _, s := range steps {
		id := s.ID()
		v.ids[id] = true
		k, _ := KindOf(s.Kind)
		for _, p := range k.Params {
			val, has := s.Get(p.Name)
			if p.Required && !has {
				v.add(file, id, "needs %s", strings.ToLower(p.Label))
				continue
			}
			if !has {
				continue
			}
			v.checkStepParam(file, id, s, p, val, vars, fnOK, fnMsg)
		}
		v.checkStepSpecifics(file, id, s, h, vars, inLoop, fnOK, fnMsg)
		if o := s.Output(); o != "" {
			vars[o] = true
		}
	}
}

func (v *validator) checkStepParam(file, id string, s *Step, p Param, val any, vars map[string]bool, fnOK func(Ref) bool, fnMsg string) {
	str, _ := val.(string)
	switch p.Type {
	case "var":
		if p.Name == "out" || str == "" {
			return
		}
		root, _, _ := strings.Cut(str, ".")
		if !vars[root] {
			v.add(file, id, "reads %s, which its node doesn't take", str)
		}
	case "file":
		if str == "" || v.env.SourceOnly {
			return
		}
		text, ok := v.b[str]
		if !ok {
			v.add(file, id, "%s doesn't exist", str)
			return
		}
		if p.Name == "schema_file" {
			v.checkDatasetSchemaFile(str, id, s, text)
		}
		if p.Name == "schema" {
			if err := compileSchema(text); err != nil {
				v.add(str, id, "the schema doesn't compile: %v", err)
			}
		}
	case "model":
		if v.env.Model != nil {
			if _, ok := v.env.Model(str); !ok {
				v.add(file, id, "model %s isn't offered", str)
			}
		}
	case "op":
		if !contains(Ops, str) {
			v.add(file, id, "unknown test %q", str)
		}
	case "choice":
		if !contains(p.Options, str) {
			v.add(file, id, "%s is %q; it must be one of %s", p.Name, str, strings.Join(p.Options, ", "))
		}
	case "fn":
		if r, ok := val.(Ref); !ok || !fnOK(r) {
			v.add(file, id, "%s", fnMsg)
		}
	case "capability":
		if err := CheckRef(str); err != nil {
			v.add(file, id, "%v", err)
		}
	case "agent":
		if str == "" {
			return
		}
		if v.env.Agent == nil {
			v.add(file, id, "%s runs only agents made for the step, not installed ones", v.host)
		} else if !v.env.Agent(str) {
			v.add(file, id, "no installed agent %s", str)
		}
	case "workflow":
		if v.env.Workflow != nil && !v.env.Workflow(str) {
			v.add(file, id, "no installed workflow %s", str)
		}
	case "binds":
		binds, ok := val.(map[string]any)
		if !ok {
			v.add(file, id, "bind must be a dict of argument names to variables")
			return
		}
		for _, name := range sortedKeys(binds) {
			ref, _ := binds[name].(string)
			root, _, _ := strings.Cut(ref, ".")
			if ref == "" || !vars[root] {
				v.add(file, id, "binds %s to %q, which no earlier step makes", name, ref)
			}
		}
	}
}

func (v *validator) checkDatasetSchemaFile(str, id string, s *Step, text string) {
	var header struct {
		Type        string
		Collections []struct{ Name, Key string }
	}
	if err := json.Unmarshal([]byte(text), &header); err != nil {
		v.add(str, id, "invalid content schema: %v", err)
		return
	}
	found := 0
	for _, c := range header.Collections {
		if c.Name == s.String("collection") {
			found++
			if c.Key == "" || (s.String("key") != "" && s.String("key") != c.Key) {
				v.add(str, id, "collection key differs from its schema")
			}
		}
	}
	if found != 1 || !datasetTypeRef.MatchString(header.Type) || (s.String("type") != "" && s.String("type") != header.Type) {
		v.add(str, id, "dataset type or collection differs from its schema")
	}
}

func (v *validator) checkStepSpecifics(file, id string, s *Step, h Header, vars map[string]bool, inLoop bool, fnOK func(Ref) bool, fnMsg string) {
	if s.Kind == "read" {
		if _, ok := h.Inputs[s.String("input")]; !ok {
			v.add(file, id, "no input named %s", s.String("input"))
		} else if !vars[s.String("input")] {
			v.add(file, id, "reads input %s, which its node doesn't take", s.String("input"))
		}
	}
	if s.Kind == "decide" {
		for _, msg := range decideProblems(s) {
			v.add(file, id, "%s", msg)
		}
	}
	if s.Kind == Dataset {
		if inLoop {
			v.add(file, id, "save as dataset outside a For each: one collection for the run, over the gathered items")
		}
		for _, msg := range datasetProblems(s) {
			v.add(file, id, "%s", msg)
		}
	}
	if s.Kind == Dedup {
		for _, msg := range dedupProblems(s) {
			v.add(file, id, "%s", msg)
		}
	}
	if s.Kind == "ask" && v.env.Model != nil {
		if limit, ok := v.env.Model(s.String("model")); ok {
			if n, _ := s.Get("max_tokens"); n != nil {
				if mt, _ := n.(int64); mt > int64(limit) {
					v.add(file, id, "max_tokens %d is over %s's cap of %d", mt, s.String("model"), limit)
				}
			}
		}
	}
	if s.Kind == Call {
		if args, ok := s.Get("args"); ok && args != nil {
			if _, isDict := args.(map[string]any); !isDict {
				v.add(file, id, "args must be a dict of argument names to values")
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
}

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

var jsonSpellings = map[string]string{"true": "True", "false": "False", "null": "None"}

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
