package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// DefinitionFile is a pipeline's definition: the control document that
// declares its header, its steps, their order and how each step's output
// feeds later ones. Each step's work is a Starlark script of its own.
const DefinitionFile = "pipeline.yaml"

// InputSource is how a step names one of the pipeline's inputs in its
// inputs: "input.<name>".
const InputSource = "input."

// Definition is pipeline.yaml read.
type Definition struct {
	Title       string           `json:"title"`
	Description string           `json:"description,omitempty"`
	Inputs      map[string]Input `json:"inputs"`
	InputOrder  []string         `json:"inputOrder"`
	Requires    []string         `json:"requires"`
	Steps       []StepDef        `json:"steps"`
}

// StepDef is one step of a definition: what it is called, the script that
// does its work, what it takes from the pipeline's inputs and from earlier
// steps' outputs, and what it must run after besides.
type StepDef struct {
	ID     string `json:"id"`
	Title  string `json:"title,omitempty"`
	Script string `json:"script"`
	// Inputs are the names the script reads from ctx["inputs"], each with
	// its source: "input.<name>" for a pipeline input, "<step>" for a
	// step's whole output, "<step>.<field>..." for a field of it.
	Inputs     map[string]string `json:"inputs,omitempty"`
	InputOrder []string          `json:"inputOrder,omitempty"`
	// After are steps it runs after without taking their output.
	After []string `json:"after,omitempty"`
}

// Header is the definition's header, as a legacy pipeline.star's
// pipeline(...) declares it.
func (d *Definition) Header() Header {
	return Header{Title: d.Title, Description: d.Description, Inputs: d.Inputs, InputOrder: d.InputOrder, Requires: d.Requires}
}

// Step finds a step by id.
func (d *Definition) Step(id string) *StepDef {
	for i := range d.Steps {
		if d.Steps[i].ID == id {
			return &d.Steps[i]
		}
	}
	return nil
}

// IsDefinition reports a pipeline written as a definition with a script
// per step. A bundle without one is a legacy pipeline.star: a whole
// Starlark program, run as it was written and never edited as steps.
func (b Bundle) IsDefinition() bool {
	_, ok := b[DefinitionFile]
	return ok
}

// Definition reads the bundle's pipeline.yaml.
func (b Bundle) Definition() (*Definition, error) {
	text, ok := b[DefinitionFile]
	if !ok {
		return nil, fmt.Errorf("flow: the pipeline has no %s", DefinitionFile)
	}
	return ReadDefinition([]byte(text))
}

// Header is the bundle's header, from pipeline.yaml or, for a legacy
// pipeline, from pipeline.star's pipeline(...).
func (b Bundle) Header() (Header, error) {
	if b.IsDefinition() {
		d, err := b.Definition()
		if err != nil {
			return Header{}, err
		}
		return d.Header(), nil
	}
	src, ok := b[FileName]
	if !ok {
		return Header{}, fmt.Errorf("flow: the pipeline has neither %s nor %s", DefinitionFile, FileName)
	}
	return ReadHeader([]byte(src))
}

var (
	stepIDPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	nameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

var definitionKeys = []string{"title", "description", "inputs", "requires", "steps"}
var stepKeys = []string{"id", "title", "script", "inputs", "after"}
var inputKeys = []string{"type", "label", "default", "dataset", "key", "where", "recipe", "params", "limit"}

// ReadDefinition reads pipeline.yaml. It refuses fields it doesn't know,
// so a misspelt one is never silently dropped.
func ReadDefinition(src []byte) (*Definition, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(src, &root); err != nil {
		return nil, fmt.Errorf("%s: %w", DefinitionFile, err)
	}
	if len(root.Content) == 0 {
		return nil, fmt.Errorf("%s: empty", DefinitionFile)
	}
	doc := root.Content[0]
	if doc.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s: a pipeline is a mapping of title, inputs, requires and steps", DefinitionFile)
	}
	d := &Definition{Inputs: map[string]Input{}, Requires: []string{}}
	err := eachPair(doc, definitionKeys, "the pipeline", func(key string, v *yaml.Node) error {
		switch key {
		case "title":
			return v.Decode(&d.Title)
		case "description":
			return v.Decode(&d.Description)
		case "requires":
			return v.Decode(&d.Requires)
		case "inputs":
			if v.Kind != yaml.MappingNode {
				return nodeErr(v, "inputs is a mapping of names to inputs")
			}
			for i := 0; i+1 < len(v.Content); i += 2 {
				name := v.Content[i].Value
				in, err := readDefInput(v.Content[i+1], name)
				if err != nil {
					return err
				}
				if _, dup := d.Inputs[name]; dup {
					return nodeErr(v.Content[i], "input %s is declared twice", name)
				}
				d.Inputs[name] = in
				d.InputOrder = append(d.InputOrder, name)
			}
		case "steps":
			if v.Kind != yaml.SequenceNode {
				return nodeErr(v, "steps is a list")
			}
			for _, sn := range v.Content {
				s, err := readStepDef(sn)
				if err != nil {
					return err
				}
				d.Steps = append(d.Steps, s)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if d.Requires == nil {
		d.Requires = []string{}
	}
	return d, nil
}

func readStepDef(n *yaml.Node) (StepDef, error) {
	if n.Kind != yaml.MappingNode {
		return StepDef{}, nodeErr(n, "a step is a mapping of id, title, script, inputs and after")
	}
	s := StepDef{}
	err := eachPair(n, stepKeys, "a step", func(key string, v *yaml.Node) error {
		switch key {
		case "id":
			return v.Decode(&s.ID)
		case "title":
			return v.Decode(&s.Title)
		case "script":
			return v.Decode(&s.Script)
		case "after":
			if v.Kind == yaml.ScalarNode {
				s.After = []string{v.Value}
				return nil
			}
			return v.Decode(&s.After)
		case "inputs":
			if v.Kind != yaml.MappingNode {
				return nodeErr(v, "a step's inputs is a mapping of names to sources")
			}
			s.Inputs = map[string]string{}
			for i := 0; i+1 < len(v.Content); i += 2 {
				name := v.Content[i].Value
				if _, dup := s.Inputs[name]; dup {
					return nodeErr(v.Content[i], "%s is taken twice", name)
				}
				var src string
				if err := v.Content[i+1].Decode(&src); err != nil {
					return nodeErr(v.Content[i+1], "%s's source is a string", name)
				}
				s.Inputs[name] = src
				s.InputOrder = append(s.InputOrder, name)
			}
		}
		return nil
	})
	return s, err
}

func readDefInput(n *yaml.Node, name string) (Input, error) {
	if n.Kind != yaml.MappingNode {
		return Input{}, nodeErr(n, "input %s is a mapping", name)
	}
	var raw map[string]any
	if err := eachPair(n, inputKeys, "input "+name, func(string, *yaml.Node) error { return nil }); err != nil {
		return Input{}, err
	}
	if err := n.Decode(&raw); err != nil {
		return Input{}, err
	}
	in := Input{}
	if v, ok := raw["default"]; ok {
		in.Default = number(v)
		delete(raw, "default")
	}
	j, err := json.Marshal(raw)
	if err != nil {
		return Input{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(j))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Input{}, nodeErr(n, "input %s: %v", name, err)
	}
	if in.IsValue() {
		if !contains(ValueTypes, in.Type) {
			return Input{}, nodeErr(n, "input %s's type is one of %s", name, strings.Join(ValueTypes, ", "))
		}
	} else if in.Dataset == "" || in.Key == "" {
		return Input{}, nodeErr(n, "input %s needs a type (a value) or a dataset and a key", name)
	}
	return in, nil
}

// number turns YAML's ints into int64, as Starlark literals read, so a
// default reads the same from either format.
func number(v any) any {
	switch n := v.(type) {
	case int:
		return int64(n)
	case []any:
		for i := range n {
			n[i] = number(n[i])
		}
	case map[string]any:
		for k := range n {
			n[k] = number(n[k])
		}
	}
	return v
}

func eachPair(n *yaml.Node, known []string, what string, fn func(string, *yaml.Node) error) error {
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !contains(known, k.Value) {
			return nodeErr(k, "%s has no field %q (it takes %s)", what, k.Value, strings.Join(known, ", "))
		}
		if seen[k.Value] {
			return nodeErr(k, "%s gives %s twice", what, k.Value)
		}
		seen[k.Value] = true
		if err := fn(k.Value, n.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

func nodeErr(n *yaml.Node, format string, args ...any) error {
	return fmt.Errorf("%s:%d: %s", DefinitionFile, n.Line, fmt.Sprintf(format, args...))
}

// Render writes the definition canonically: fields in a fixed order,
// inputs and step inputs in the order they were declared.
func (d *Definition) Render() string {
	doc := mapping()
	put(doc, "title", scalar(d.Title))
	if d.Description != "" {
		put(doc, "description", scalar(d.Description))
	}
	ins := mapping()
	for _, name := range orderOf(d.InputOrder, d.Inputs) {
		ins.Content = append(ins.Content, scalar(name), inputNode(d.Inputs[name]))
	}
	put(doc, "inputs", ins)
	reqs := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, r := range d.Requires {
		reqs.Content = append(reqs.Content, scalar(r))
	}
	put(doc, "requires", reqs)
	steps := &yaml.Node{Kind: yaml.SequenceNode}
	for _, s := range d.Steps {
		sn := mapping()
		put(sn, "id", scalar(s.ID))
		if s.Title != "" {
			put(sn, "title", scalar(s.Title))
		}
		put(sn, "script", scalar(s.Script))
		if len(s.Inputs) > 0 {
			m := mapping()
			for _, name := range orderOf(s.InputOrder, s.Inputs) {
				m.Content = append(m.Content, scalar(name), scalar(s.Inputs[name]))
			}
			put(sn, "inputs", m)
		}
		if len(s.After) > 0 {
			after := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
			for _, a := range s.After {
				after.Content = append(after.Content, scalar(a))
			}
			put(sn, "after", after)
		}
		steps.Content = append(steps.Content, sn)
	}
	if len(steps.Content) == 0 {
		steps.Style = yaml.FlowStyle
	}
	put(doc, "steps", steps)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	_ = enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{doc}})
	_ = enc.Close()
	return buf.String()
}

func inputNode(in Input) *yaml.Node {
	m := mapping()
	m.Style = yaml.FlowStyle
	str := func(k, v string) {
		if v != "" {
			put(m, k, scalar(v))
		}
	}
	if in.IsValue() {
		str("type", in.Type)
		str("label", in.Label)
		if in.Default != nil {
			var n yaml.Node
			_ = n.Encode(in.Default)
			put(m, "default", &n)
		}
		return m
	}
	str("dataset", in.Dataset)
	str("key", in.Key)
	str("label", in.Label)
	str("where", in.Where)
	str("recipe", in.Recipe)
	if len(in.Params) > 0 {
		var n yaml.Node
		_ = n.Encode(in.Params)
		put(m, "params", &n)
	}
	if in.Limit > 0 {
		var n yaml.Node
		_ = n.Encode(in.Limit)
		put(m, "limit", &n)
	}
	return m
}

func mapping() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode} }

func put(m *yaml.Node, k string, v *yaml.Node) { m.Content = append(m.Content, scalar(k), v) }

func scalar(s string) *yaml.Node {
	n := &yaml.Node{}
	_ = n.Encode(s)
	return n
}

// orderOf is the declared order when it covers the map, else sorted names.
func orderOf[V any](order []string, m map[string]V) []string {
	if len(order) == len(m) {
		ok := true
		for _, k := range order {
			if _, has := m[k]; !has {
				ok = false
			}
		}
		if ok {
			return order
		}
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Source is a step input's source read: a pipeline input (Input set), or
// a step's output (Step set) with an optional field path into it.
type Source struct {
	Input string
	Step  string
	Path  []string
}

// ReadSource reads "input.<name>", "<step>" or "<step>.<field>...".
func ReadSource(s string) (Source, error) {
	if name, ok := strings.CutPrefix(s, InputSource); ok {
		if !nameRE.MatchString(name) {
			return Source{}, fmt.Errorf("%q names no pipeline input", s)
		}
		return Source{Input: name}, nil
	}
	parts := strings.Split(s, ".")
	if !stepIDPattern.MatchString(parts[0]) {
		return Source{}, fmt.Errorf("%q is neither input.<name> nor <step>[.<field>]", s)
	}
	for _, p := range parts[1:] {
		if p == "" {
			return Source{}, fmt.Errorf("%q has an empty field", s)
		}
	}
	return Source{Step: parts[0], Path: parts[1:]}, nil
}

// Needs are the steps a step runs after: those whose output it takes and
// those it names in after, in that order, each once.
func (s StepDef) Needs() []string {
	var out []string
	for _, name := range orderOf(s.InputOrder, s.Inputs) {
		if src, err := ReadSource(s.Inputs[name]); err == nil && src.Step != "" && !contains(out, src.Step) {
			out = append(out, src.Step)
		}
	}
	for _, a := range s.After {
		if !contains(out, a) {
			out = append(out, a)
		}
	}
	return out
}

// Order is the order a run takes the steps in: every step after what it
// needs, and otherwise in the order they are listed. It fails on a step
// that needs one that doesn't exist, and on a cycle.
func (d *Definition) Order() ([]StepDef, error) {
	index := map[string]int{}
	for i, s := range d.Steps {
		if _, dup := index[s.ID]; dup {
			return nil, fmt.Errorf("two steps are called %s", s.ID)
		}
		index[s.ID] = i
	}
	for _, s := range d.Steps {
		for _, n := range s.Needs() {
			if _, ok := index[n]; !ok {
				return nil, fmt.Errorf("step %s needs %s, which isn't a step", s.ID, n)
			}
			if n == s.ID {
				return nil, fmt.Errorf("step %s needs itself", s.ID)
			}
		}
	}
	done := map[string]bool{}
	out := make([]StepDef, 0, len(d.Steps))
	for len(out) < len(d.Steps) {
		progressed := false
		for _, s := range d.Steps {
			if done[s.ID] {
				continue
			}
			ready := true
			for _, n := range s.Needs() {
				ready = ready && done[n]
			}
			if ready {
				done[s.ID] = true
				out = append(out, s)
				progressed = true
				break
			}
		}
		if !progressed {
			var stuck []string
			for _, s := range d.Steps {
				if !done[s.ID] {
					stuck = append(stuck, s.ID)
				}
			}
			return nil, fmt.Errorf("steps %s need each other in a cycle", strings.Join(stuck, ", "))
		}
	}
	return out, nil
}

// ScriptPath is where a new step's script goes.
func ScriptPath(id string) string { return "steps/" + id + ".star" }

// StepTemplate is a new step's script: run(ctx), returning what later
// steps may take.
func StepTemplate(s StepDef) string {
	var b strings.Builder
	title := s.Title
	if title == "" {
		title = s.ID
	}
	b.WriteString(`"""` + strings.ReplaceAll(title, `"""`, `'''`) + `."""` + "\n\n")
	b.WriteString("def run(ctx):\n")
	names := orderOf(s.InputOrder, s.Inputs)
	if len(names) == 0 {
		b.WriteString("    # This step takes nothing yet. Wire inputs in pipeline.yaml and\n")
		b.WriteString("    # read them from ctx[\"inputs\"]. What run returns is this step's output.\n")
		b.WriteString("    return None\n")
		return b.String()
	}
	b.WriteString("    # What run returns is this step's output, which later steps may take.\n")
	for _, n := range names {
		b.WriteString("    " + n + " = ctx[\"inputs\"][" + strconv.Quote(n) + "]\n")
	}
	b.WriteString("    return " + names[0] + "\n")
	return b.String()
}

// NewDefinition is a new pipeline: its pipeline.yaml with no steps yet.
func NewDefinition(h Header) Bundle {
	d := &Definition{Title: h.Title, Description: h.Description, Inputs: h.Inputs, InputOrder: h.InputOrder, Requires: h.Requires}
	if d.Inputs == nil {
		d.Inputs = map[string]Input{}
	}
	if d.Requires == nil {
		d.Requires = []string{}
	}
	return Bundle{DefinitionFile: d.Render()}
}
