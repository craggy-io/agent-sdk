package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// DefinitionFile is a flow's definition (the contribution kind
// core.flow@1): the control document that declares its kind and header,
// its steps, their order, how each step's output feeds later ones, each
// step's carrier (a Starlark script, a capability, an agent, a workflow,
// another flow or a station: the control language's one carrier,
// docs/common-form-adr.md in craggy-harness), what it repeats over, and
// the gates its work waits at.
const DefinitionFile = "flow.yaml"

// ContributionKind is the contribution kind a flow is published under.
const ContributionKind = "core.flow@1"

// LegacyDefinitionFile is the pipeline.yaml a pipeline was declared in
// before flows. Only Upgrade reads it.
const LegacyDefinitionFile = "pipeline.yaml"

// InputSource is how a step names one of the flow's inputs in its
// inputs: "input.<name>".
const InputSource = "input."

// ItemSource is how a step that repeats (forEach) names the item it runs
// on: "item", or "item.<field>".
const ItemSource = "item"

// Definition is flow.yaml read. Its kind is always ContributionKind:
// ReadDefinition refuses a document that names another or none.
type Definition struct {
	Title       string           `json:"title"`
	Description string           `json:"description,omitempty"`
	Inputs      map[string]Input `json:"inputs"`
	InputOrder  []string         `json:"inputOrder"`
	// Outputs are what a run of the flow answers with, each a source as a
	// step takes one: "<step>" or "<step>.<field>...". A flow that calls
	// this one takes them as that step's output.
	Outputs     map[string]string `json:"outputs,omitempty"`
	OutputOrder []string          `json:"outputOrder,omitempty"`
	Requires    []string          `json:"requires"`
	// Limits are what one run of the whole flow may use: usd, minutes,
	// calls.
	Limits map[string]any `json:"limits,omitempty"`
	// Takes are the types of what a run starts on in the lab, when it
	// starts on something: what a campaign's targets must be.
	Takes []string `json:"takes,omitempty"`
	// Version is the author's count of the flow's revisions.
	Version int       `json:"version,omitempty"`
	Steps   []StepDef `json:"steps"`
}

// Each is a step that repeats over what the lab holds: the artifacts of
// a type a step before it made (Type), or the rows of the tables of a
// type it made (Rows), kept by Where and named by Key. From is that step.
type Each struct {
	From  string         `json:"from"`
	Type  string         `json:"type,omitempty"`
	Rows  string         `json:"rows,omitempty"`
	Where map[string]any `json:"where,omitempty"`
	Key   string         `json:"key,omitempty"`
}

// Gate is a check a step's work waits at: before it starts, or before it
// is done. When and Else are the control language's (the host checks
// them): a gate whose when is {decision: person} waits for a person's
// answer on that one work item.
type Gate struct {
	At      string `json:"at"`
	When    any    `json:"when"`
	Else    string `json:"else,omitempty"`
	Retries int    `json:"retries,omitempty"`
	Expires int    `json:"expires,omitempty"`
}

// Gate moments.
const (
	BeforeStart = "before-start"
	BeforeDone  = "before-done"
)

// Step kinds: what a step runs.
const (
	RunScript     = "script"
	RunCapability = "capability"
	RunAgent      = "agent"
	RunWorkflow   = "workflow"
	RunFlow       = "flow"
	RunStation    = "station"
)

// Carrier is what does a step's work, written under the step's carrier:
// exactly one of Script, Capability, Agent with Goal, Workflow, Flow and
// Station. An agent step may leave Agent empty for the host's default
// agent, and then says its Goal; Guidance and Output are an agent's: what
// it is told beside its goal, and the JSON Schema its answer ends with.
type Carrier struct {
	Script     string         `json:"script,omitempty"`
	Agent      string         `json:"agent,omitempty"`
	Goal       string         `json:"goal,omitempty"`
	Guidance   []string       `json:"guidance,omitempty"`
	Output     map[string]any `json:"output,omitempty"`
	Capability string         `json:"capability,omitempty"`
	Workflow   string         `json:"workflow,omitempty"`
	// Flow names another flow the step runs and waits for: an installed
	// one as <bundle>/<id>, pinned to the release installed when the
	// calling run starts, or <bundle>/<id>@<digest> to pin one.
	Flow string `json:"flow,omitempty"`
	// Station runs the step at a station, a reusable gated step:
	// <station> of the flow's own bundle, <bundle>/<station>, or
	// lab/<name> of the lab's own; the step's with are what it is given.
	Station string `json:"station,omitempty"`
}

// carrierKeys are what a carrier is written with.
var carrierKeys = []string{"script", "agent", "goal", "guidance", "output", "capability", "workflow", "flow", "station"}

// StepDef is one step of a definition: what it is called, what does its
// work, what it takes from the flow's inputs and from earlier steps'
// outputs, what it must run after besides, what it repeats over, and the
// gates its work waits at.
type StepDef struct {
	ID      string  `json:"id"`
	Title   string  `json:"title,omitempty"`
	Carrier Carrier `json:"carrier"`
	// Inputs are the names the step's work reads (a script's
	// ctx["inputs"], a capability's arguments, an agent's brief), each
	// with its source: "input.<name>" for a flow input, "<step>" for a
	// step's whole output, "<step>.<field>..." for a field of it, and in
	// a step that repeats "item" or "item.<field>" for what it runs on.
	Inputs     map[string]string `json:"inputs,omitempty"`
	InputOrder []string          `json:"inputOrder,omitempty"`
	// With are fixed values the step's work is given beside its inputs.
	With map[string]any `json:"with,omitempty"`
	// After are steps it runs after without taking their output.
	After []string `json:"after,omitempty"`
	// ForEach makes the step a work item per thing it runs on: each
	// element of a list ("input.<name>", "<step>", "<step>.<field>"), or,
	// for a step that itself repeats, each of its items once it is done.
	// Key is the field of an element that names its item; an element's
	// place in the list when empty.
	ForEach string `json:"forEach,omitempty"`
	Key     string `json:"key,omitempty"`
	// When and Else say whether an item of the step runs at all: the
	// control language's transition, checked by the host.
	When any    `json:"when,omitempty"`
	Else string `json:"else,omitempty"`
	// Gates are the checks each of its items waits at.
	Gates []Gate `json:"gates,omitempty"`
	// Limits are what one item's run may use: usd, minutes.
	Limits map[string]any `json:"limits,omitempty"`
	// Emits are the types of what the step leaves in the lab, when it
	// leaves any: its work is done when the lab holds each.
	Emits []string `json:"emits,omitempty"`
	// Follows is the step whose work in the lab this one runs on, once,
	// after it is done: what a station step is brought. After only waits.
	Follows string `json:"follows,omitempty"`
	// Each makes the step a work item per artifact or row of the lab a
	// step before it made (forEach written as a mapping).
	Each *Each `json:"each,omitempty"`
	// Accepts are the types of what the lab must hold for the step to be
	// ready; Requires the capabilities it needs installed.
	Accepts  []string `json:"accepts,omitempty"`
	Requires []string `json:"requires,omitempty"`
	// Show is what a step's figure counts: {count: items|rows} or {sum: rows}.
	Show map[string]any `json:"show,omitempty"`
}

// Kind is what runs the step: its carrier's kind.
func (s StepDef) Kind() string { return s.Carrier.Kind() }

// Runs is what the step names to run: its carrier's name.
func (s StepDef) Runs() string { return s.Carrier.Runs() }

// Kind is which carrier c is: RunScript, RunCapability, RunAgent,
// RunWorkflow, RunFlow or RunStation; empty for none.
func (s Carrier) Kind() string {
	switch {
	case s.Script != "":
		return RunScript
	case s.Capability != "":
		return RunCapability
	case s.Workflow != "":
		return RunWorkflow
	case s.Flow != "":
		return RunFlow
	case s.Station != "":
		return RunStation
	case s.Agent != "" || s.Goal != "":
		return RunAgent
	}
	return ""
}

// Runs is what c names to run: its script, capability, agent (or its goal
// for the default agent), workflow, flow or station.
func (s Carrier) Runs() string {
	switch s.Kind() {
	case RunScript:
		return s.Script
	case RunCapability:
		return s.Capability
	case RunWorkflow:
		return s.Workflow
	case RunFlow:
		return s.Flow
	case RunStation:
		return s.Station
	case RunAgent:
		if s.Agent != "" {
			return s.Agent
		}
		return s.Goal
	}
	return ""
}

// Asks reports whether a gate of the step waits on a person.
func (s StepDef) Asks() bool {
	for _, g := range s.Gates {
		if g.Else == "ask" || mentionsDecision(g.When) {
			return true
		}
	}
	return false
}

func mentionsDecision(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if k == "decision" || mentionsDecision(e) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if mentionsDecision(e) {
				return true
			}
		}
	}
	return false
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

var definitionKeys = []string{"kind", "title", "description", "version", "takes", "inputs", "outputs", "requires", "limits", "steps"}
var stepKeys = []string{"id", "title", "carrier", "inputs", "with", "after",
	"forEach", "key", "when", "else", "gates", "limits", "emits", "accepts", "requires", "show", "follows"}
var eachKeys = []string{"from", "type", "rows", "where", "key"}
var gateKeys = []string{"at", "when", "else", "retries", "expires"}
var inputKeys = []string{"type", "label", "default", "dataset", "key", "where", "recipe", "params", "limit"}

// ReadDefinition reads flow.yaml. It refuses fields it doesn't know, so a
// misspelt one is never silently dropped, and a document that doesn't say
// it is a flow (kind: core.flow@1). A step's carrier written beside its
// other fields, as flows were before the common form, is refused with what
// to write instead: only Upgrade reads that spelling.
func ReadDefinition(src []byte) (*Definition, error) { return readDefinition(src, false) }

// readDefinition reads flow.yaml; legacy also reads the spelling before
// the common form: no kind, and a step's carrier beside its other fields.
func readDefinition(src []byte, legacy bool) (*Definition, error) {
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
	kind := ""
	err := eachPair(doc, definitionKeys, "the pipeline", func(key string, v *yaml.Node) error {
		switch key {
		case "kind":
			if err := v.Decode(&kind); err != nil || kind != ContributionKind {
				return nodeErr(v, "kind is %s: a flow says it is one", ContributionKind)
			}
		case "title":
			return v.Decode(&d.Title)
		case "description":
			return v.Decode(&d.Description)
		case "requires":
			return v.Decode(&d.Requires)
		case "takes":
			return v.Decode(&d.Takes)
		case "version":
			return v.Decode(&d.Version)
		case "limits":
			return decodeAny(v, &d.Limits)
		case "outputs":
			m, order, err := sources(v, "outputs")
			d.Outputs, d.OutputOrder = m, order
			return err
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
				s, err := readStepDef(sn, legacy)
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
	if kind == "" && !legacy {
		return nil, nodeErr(doc, "a flow says what it is first: kind: %s", ContributionKind)
	}
	if d.Requires == nil {
		d.Requires = []string{}
	}
	return d, nil
}

// readCarrier reads a step's carrier mapping, or, in a legacy step, one
// of its keys written beside the step's other fields.
func readCarrier(c *Carrier, key string, v *yaml.Node) error {
	switch key {
	case "script":
		return v.Decode(&c.Script)
	case "capability":
		return v.Decode(&c.Capability)
	case "agent":
		return v.Decode(&c.Agent)
	case "goal":
		return v.Decode(&c.Goal)
	case "workflow":
		return v.Decode(&c.Workflow)
	case "flow":
		return v.Decode(&c.Flow)
	case "station":
		return v.Decode(&c.Station)
	case "guidance":
		return v.Decode(&c.Guidance)
	case "output":
		return decodeAny(v, &c.Output)
	}
	return nil
}

func readStepDef(n *yaml.Node, legacy bool) (StepDef, error) {
	if n.Kind != yaml.MappingNode {
		return StepDef{}, nodeErr(n, "a step is a mapping of id, title, its carrier, inputs and after")
	}
	s := StepDef{}
	known := stepKeys
	if legacy {
		known = append(slices.Clone(stepKeys), carrierKeys...)
	} else {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if k := n.Content[i]; slices.Contains(carrierKeys, k.Value) {
				return StepDef{}, nodeErr(k, "a step's %s is said under its carrier: write carrier: {%s: ...}", k.Value, k.Value)
			}
		}
	}
	err := eachPair(n, known, "a step", func(key string, v *yaml.Node) error {
		if slices.Contains(carrierKeys, key) {
			return readCarrier(&s.Carrier, key, v)
		}
		switch key {
		case "id":
			return v.Decode(&s.ID)
		case "title":
			return v.Decode(&s.Title)
		case "carrier":
			if v.Kind != yaml.MappingNode {
				return nodeErr(v, "a step's carrier is a mapping of one of script, agent with goal, capability, workflow, flow or station")
			}
			return eachPair(v, carrierKeys, "a step's carrier", func(k string, cv *yaml.Node) error {
				return readCarrier(&s.Carrier, k, cv)
			})
		case "forEach":
			if v.Kind == yaml.MappingNode {
				e := &Each{}
				if err := eachPair(v, eachKeys, "a forEach over the lab", func(k string, ev *yaml.Node) error {
					switch k {
					case "from":
						return ev.Decode(&e.From)
					case "type":
						return ev.Decode(&e.Type)
					case "rows":
						return ev.Decode(&e.Rows)
					case "key":
						return ev.Decode(&e.Key)
					case "where":
						return decodeAny(ev, &e.Where)
					}
					return nil
				}); err != nil {
					return err
				}
				s.Each = e
				return nil
			}
			return v.Decode(&s.ForEach)
		case "follows":
			return v.Decode(&s.Follows)
		case "accepts":
			return v.Decode(&s.Accepts)
		case "requires":
			return v.Decode(&s.Requires)
		case "show":
			return decodeAny(v, &s.Show)
		case "key":
			return v.Decode(&s.Key)
		case "else":
			return v.Decode(&s.Else)
		case "when":
			return decodeAny(v, &s.When)
		case "with":
			return decodeAny(v, &s.With)
		case "limits":
			return decodeAny(v, &s.Limits)
		case "emits":
			if v.Kind == yaml.ScalarNode {
				s.Emits = []string{v.Value}
				return nil
			}
			return v.Decode(&s.Emits)
		case "gates":
			if v.Kind != yaml.SequenceNode {
				return nodeErr(v, "a step's gates is a list")
			}
			for _, gn := range v.Content {
				if gn.Kind != yaml.MappingNode {
					return nodeErr(gn, "a gate is a mapping of at, when, else, retries and expires")
				}
				var g Gate
				if err := eachPair(gn, gateKeys, "a gate", func(k string, gv *yaml.Node) error {
					switch k {
					case "at":
						return gv.Decode(&g.At)
					case "when":
						return decodeAny(gv, &g.When)
					case "else":
						return gv.Decode(&g.Else)
					case "retries":
						return gv.Decode(&g.Retries)
					case "expires":
						return gv.Decode(&g.Expires)
					}
					return nil
				}); err != nil {
					return err
				}
				s.Gates = append(s.Gates, g)
			}
		case "after":
			if v.Kind == yaml.ScalarNode {
				s.After = []string{v.Value}
				return nil
			}
			return v.Decode(&s.After)
		case "inputs":
			m, order, err := sources(v, "a step's inputs")
			s.Inputs, s.InputOrder = m, order
			return err
		}
		return nil
	})
	return s, err
}

// sources reads a mapping of names to sources, in its order.
func sources(v *yaml.Node, what string) (map[string]string, []string, error) {
	if v.Kind != yaml.MappingNode {
		return nil, nil, nodeErr(v, "%s is a mapping of names to sources", what)
	}
	m := map[string]string{}
	var order []string
	for i := 0; i+1 < len(v.Content); i += 2 {
		name := v.Content[i].Value
		if _, dup := m[name]; dup {
			return nil, nil, nodeErr(v.Content[i], "%s is given twice", name)
		}
		var src string
		if err := v.Content[i+1].Decode(&src); err != nil {
			return nil, nil, nodeErr(v.Content[i+1], "%s's source is a string", name)
		}
		m[name] = src
		order = append(order, name)
	}
	return m, order, nil
}

// decodeAny reads a node as JSON reads it: maps of strings, lists,
// numbers as int64 or float64.
func decodeAny[T any](v *yaml.Node, out *T) error {
	var raw any
	if err := v.Decode(&raw); err != nil {
		return err
	}
	raw = number(jsonish(raw))
	j, err := json.Marshal(raw)
	if err != nil {
		return nodeErr(v, "%v", err)
	}
	return json.Unmarshal(j, out)
}

// jsonish makes YAML's maps JSON's.
func jsonish(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = jsonish(e)
		}
		return t
	case map[any]any:
		out := map[string]any{}
		for k, e := range t {
			out[fmt.Sprint(k)] = jsonish(e)
		}
		return out
	case []any:
		for i, e := range t {
			t[i] = jsonish(e)
		}
	}
	return v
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
	put(doc, "kind", scalar(ContributionKind))
	put(doc, "title", scalar(d.Title))
	if d.Description != "" {
		put(doc, "description", scalar(d.Description))
	}
	ins := mapping()
	for _, name := range orderOf(d.InputOrder, d.Inputs) {
		ins.Content = append(ins.Content, scalar(name), inputNode(d.Inputs[name]))
	}
	put(doc, "inputs", ins)
	if len(d.Outputs) > 0 {
		m := mapping()
		for _, name := range orderOf(d.OutputOrder, d.Outputs) {
			m.Content = append(m.Content, scalar(name), scalar(d.Outputs[name]))
		}
		put(doc, "outputs", m)
	}
	reqs := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, r := range d.Requires {
		reqs.Content = append(reqs.Content, scalar(r))
	}
	put(doc, "requires", reqs)
	if len(d.Limits) > 0 {
		put(doc, "limits", flowNode(d.Limits))
	}
	if d.Version > 0 {
		put(doc, "version", flowNode(d.Version))
	}
	if len(d.Takes) > 0 {
		put(doc, "takes", flowList(d.Takes))
	}
	steps := &yaml.Node{Kind: yaml.SequenceNode}
	for _, s := range d.Steps {
		sn := mapping()
		put(sn, "id", scalar(s.ID))
		if s.Title != "" {
			put(sn, "title", scalar(s.Title))
		}
		if c := carrierNode(s.Carrier); c != nil {
			put(sn, "carrier", c)
		}
		for _, kv := range [][2]string{{"follows", s.Follows}, {"forEach", s.ForEach}, {"key", s.Key}} {
			if kv[1] != "" {
				put(sn, kv[0], scalar(kv[1]))
			}
		}
		if len(s.Inputs) > 0 {
			m := mapping()
			for _, name := range orderOf(s.InputOrder, s.Inputs) {
				m.Content = append(m.Content, scalar(name), scalar(s.Inputs[name]))
			}
			put(sn, "inputs", m)
		}
		if len(s.With) > 0 {
			put(sn, "with", flowNode(s.With))
		}
		if len(s.After) > 0 {
			put(sn, "after", flowList(s.After))
		}
		if s.When != nil {
			put(sn, "when", flowNode(s.When))
		}
		if s.Else != "" {
			put(sn, "else", scalar(s.Else))
		}
		if len(s.Gates) > 0 {
			gates := &yaml.Node{Kind: yaml.SequenceNode}
			for _, g := range s.Gates {
				gn := mapping()
				gn.Style = yaml.FlowStyle
				put(gn, "at", scalar(g.At))
				put(gn, "when", flowNode(g.When))
				if g.Else != "" {
					put(gn, "else", scalar(g.Else))
				}
				if g.Retries > 0 {
					put(gn, "retries", flowNode(g.Retries))
				}
				if g.Expires > 0 {
					put(gn, "expires", flowNode(g.Expires))
				}
				gates.Content = append(gates.Content, gn)
			}
			put(sn, "gates", gates)
		}
		if len(s.Limits) > 0 {
			put(sn, "limits", flowNode(s.Limits))
		}
		if s.Each != nil {
			e := mapping()
			e.Style = yaml.FlowStyle
			put(e, "from", scalar(s.Each.From))
			for _, kv := range [][2]string{{"type", s.Each.Type}, {"rows", s.Each.Rows}} {
				if kv[1] != "" {
					put(e, kv[0], scalar(kv[1]))
				}
			}
			if len(s.Each.Where) > 0 {
				put(e, "where", flowNode(s.Each.Where))
			}
			if s.Each.Key != "" {
				put(e, "key", scalar(s.Each.Key))
			}
			put(sn, "forEach", e)
		}
		if len(s.Accepts) > 0 {
			put(sn, "accepts", flowList(s.Accepts))
		}
		if len(s.Emits) > 0 {
			put(sn, "emits", flowList(s.Emits))
		}
		if len(s.Requires) > 0 {
			put(sn, "requires", flowList(s.Requires))
		}
		if len(s.Show) > 0 {
			put(sn, "show", flowNode(s.Show))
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

// carrierNode writes a step's carrier: on one line when it names one
// thing, and as a mapping when it is an agent's goal.
func carrierNode(c Carrier) *yaml.Node {
	m := mapping()
	for _, kv := range [][2]string{{"script", c.Script}, {"capability", c.Capability}, {"workflow", c.Workflow},
		{"flow", c.Flow}, {"station", c.Station}, {"agent", c.Agent}, {"goal", c.Goal}} {
		if kv[1] != "" {
			put(m, kv[0], scalar(kv[1]))
		}
	}
	if len(c.Guidance) > 0 {
		g := &yaml.Node{Kind: yaml.SequenceNode}
		for _, line := range c.Guidance {
			g.Content = append(g.Content, scalar(line))
		}
		put(m, "guidance", g)
	}
	if len(c.Output) > 0 {
		put(m, "output", flowNode(c.Output))
	}
	if len(m.Content) == 0 {
		return nil
	}
	if c.Kind() != RunAgent {
		m.Style = yaml.FlowStyle
	}
	return m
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

// flowNode is a value written inline, its maps with sorted keys.
func flowNode(v any) *yaml.Node {
	var n yaml.Node
	_ = n.Encode(number(v))
	var style func(*yaml.Node)
	style = func(n *yaml.Node) {
		if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
			n.Style = yaml.FlowStyle
		}
		for _, c := range n.Content {
			style(c)
		}
	}
	style(&n)
	return &n
}

func flowList(items []string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle}
	for _, a := range items {
		n.Content = append(n.Content, scalar(a))
	}
	return n
}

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

// Source is a step input's source read: a flow input (Input set), the
// item a repeating step runs on (Item set), or a step's output (Step set),
// with an optional field path into it.
type Source struct {
	Input string
	Item  bool
	Step  string
	Path  []string
}

// ReadSource reads "input.<name>", "item[.<field>...]", "<step>" or
// "<step>.<field>...".
func ReadSource(s string) (Source, error) {
	if name, ok := strings.CutPrefix(s, InputSource); ok {
		if !nameRE.MatchString(name) {
			return Source{}, fmt.Errorf("%q names no flow input", s)
		}
		return Source{Input: name}, nil
	}
	if s == ItemSource || strings.HasPrefix(s, ItemSource+".") {
		parts := strings.Split(s, ".")
		for _, p := range parts[1:] {
			if p == "" {
				return Source{}, fmt.Errorf("%q has an empty field", s)
			}
		}
		return Source{Item: true, Path: parts[1:]}, nil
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
	if src, err := ReadSource(s.ForEach); s.ForEach != "" && err == nil && src.Step != "" {
		out = append(out, src.Step)
	}
	if s.Each != nil && s.Each.From != "" {
		out = append(out, s.Each.From)
	}
	if s.Follows != "" && !contains(out, s.Follows) {
		out = append(out, s.Follows)
	}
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
		b.WriteString("    # This step takes nothing yet. Wire inputs in flow.yaml and\n")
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
