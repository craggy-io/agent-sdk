package flow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/craggy-io/graph-services/codec"
	"github.com/craggy-io/graph-services/ir"
)

// DefinitionFile is a flow's canonical definition file (kind core.flow@1).
const DefinitionFile = "flow.yaml"

// ContributionKind is the contribution kind a flow is published under.
var ContributionKind = ir.FlowKind.ID().String()

// InputSource prefixes a flow input name in Starlark PLAN wiring.
const InputSource = "input."

// Gate moments.
const (
	BeforeStart = ir.GateBeforeStart
	BeforeDone  = ir.GateBeforeDone
)

// Carrier kinds for leaf nodes.
const (
	RunScript     = "script"
	RunCapability = "capability"
	RunAgent      = "agent"
	RunWorkflow   = "workflow"
	RunFlow       = "flow"
	RunStation    = "station"
)

var (
	stepIDPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)
	nameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ReadDefinition decodes canonical core.flow@1 YAML/JSON into *ir.Node using graph-services/codec.
func ReadDefinition(src []byte) (*ir.Node, error) {
	n, err := codec.DecodeNode(src)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", DefinitionFile, err)
	}
	if n.Kind != ContributionKind {
		return nil, fmt.Errorf("%s: kind must be %s, got %q", DefinitionFile, ContributionKind, n.Kind)
	}
	if n.Body.Kind != ir.BodyGraph {
		return nil, fmt.Errorf("%s: body.kind must be %s, got %q", DefinitionFile, ir.BodyGraph, n.Body.Kind)
	}
	if n.Body.Nodes == nil {
		n.Body.Nodes = map[string]ir.ChildNode{}
	}
	return n, nil
}

// RenderDefinition encodes n into canonical YAML using graph-services/codec.
func RenderDefinition(n *ir.Node) (string, error) {
	raw, err := codec.EncodeNode(n)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// IsDefinition reports whether b contains a canonical flow.yaml definition.
func (b Bundle) IsDefinition() bool {
	_, ok := b[DefinitionFile]
	return ok
}

// Definition decodes the bundle's flow.yaml into *ir.Node.
func (b Bundle) Definition() (*ir.Node, error) {
	text, ok := b[DefinitionFile]
	if !ok {
		return nil, fmt.Errorf("flow: the flow has no %s", DefinitionFile)
	}
	return ReadDefinition([]byte(text))
}

// Header returns the flow's summary Header derived from flow.yaml.
func (b Bundle) Header() (Header, error) {
	n, err := b.Definition()
	if err != nil {
		return Header{}, err
	}
	return HeaderFromNode(n), nil
}

// HeaderFromNode extracts a Header from a canonical *ir.Node.
func HeaderFromNode(n *ir.Node) Header {
	h := Header{
		Title:       n.Title,
		Description: n.Description,
		Inputs:      map[string]Input{},
		Requires:    slices.Clone(n.Requires),
	}
	if h.Requires == nil {
		h.Requires = []string{}
	}
	metaInputs := readMetaInputs(n.Meta)
	for _, p := range n.Ports.In {
		h.InputOrder = append(h.InputOrder, p.Name)
		if in, ok := metaInputs[p.Name]; ok {
			h.Inputs[p.Name] = in
			continue
		}
		typ := p.Type
		if !contains(ValueTypes, typ) {
			typ = "json"
		}
		h.Inputs[p.Name] = Input{Type: typ, Label: p.Description}
	}
	for name, in := range metaInputs {
		if _, exists := h.Inputs[name]; !exists {
			h.InputOrder = append(h.InputOrder, name)
			h.Inputs[name] = in
		}
	}
	return h
}

func readMetaInputs(meta map[string]any) map[string]Input {
	if len(meta) == 0 {
		return nil
	}
	raw, ok := meta["inputs"]
	if !ok || raw == nil {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}
	var out map[string]Input
	if json.Unmarshal(data, &out) != nil {
		return nil
	}
	return out
}

func writeMetaInputs(n *ir.Node, inputs map[string]Input) {
	if len(inputs) == 0 {
		if n.Meta != nil {
			delete(n.Meta, "inputs")
			if len(n.Meta) == 0 {
				n.Meta = nil
			}
		}
		return
	}
	if n.Meta == nil {
		n.Meta = map[string]any{}
	}
	raw, _ := json.Marshal(inputs)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	n.Meta["inputs"] = m
}

// NewDefinition creates a new canonical core.flow@1 bundle from h.
func NewDefinition(h Header) Bundle {
	reqs := slices.Clone(h.Requires)
	if reqs == nil {
		reqs = []string{}
	}
	n := &ir.Node{
		Kind:        ContributionKind,
		Title:       h.Title,
		Description: h.Description,
		Archetype:   "craggy.flow@1",
		Requires:    reqs,
		Body: ir.Body{
			Kind:  ir.BodyGraph,
			Nodes: map[string]ir.ChildNode{},
		},
	}
	for _, name := range orderOf(h.InputOrder, h.Inputs) {
		in := h.Inputs[name]
		typ := in.Type
		if !in.IsValue() {
			typ = "dataset.rows"
		}
		n.Ports.In = append(n.Ports.In, ir.Port{
			Name:        name,
			Type:        typ,
			Description: in.Label,
		})
	}
	if len(h.Inputs) > 0 {
		writeMetaInputs(n, h.Inputs)
	}
	rendered, _ := RenderDefinition(n)
	return Bundle{DefinitionFile: rendered}
}

// ChildCarrier returns the leaf carrier of c if c has an inline leaf node.
func ChildCarrier(c ir.ChildNode) *ir.Carrier {
	if c.Inline != nil && c.Inline.Body.Kind == ir.BodyLeaf {
		return c.Inline.Body.Carrier
	}
	return nil
}

// ChildAsks reports whether any gate on c or its inline node waits on a person.
func ChildAsks(c ir.ChildNode) bool {
	if gatesAsk(c.Gates) {
		return true
	}
	return c.Inline != nil && gatesAsk(c.Inline.Gates)
}

func gatesAsk(gates []ir.Gate) bool {
	for _, g := range gates {
		if g.Else == ir.ElseAsk || mentionsDecision(g.When) {
			return true
		}
	}
	return false
}

func mentionsDecision(v any) bool {
	switch t := v.(type) {
	case ir.When:
		return mentionsDecision(map[string]any(t))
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

// ChildNeeds returns the unique sibling child IDs that cid depends on via
// edges, forEach.over, and after, in deterministic order.
func ChildNeeds(n *ir.Node, cid string) []string {
	if n == nil || n.Body.Kind != ir.BodyGraph {
		return nil
	}
	c, ok := n.Body.Nodes[cid]
	if !ok {
		return nil
	}
	var out []string
	add := func(dep string) {
		if dep != "" && dep != "self" && !contains(out, dep) {
			out = append(out, dep)
		}
	}
	if c.ForEach != nil {
		if ep, ok := ir.ParseEndpoint(c.ForEach.Over); ok {
			add(ep.Node)
		}
	}
	for _, e := range n.Body.Edges {
		toEp, ok1 := ir.ParseEndpoint(e.To)
		fromEp, ok2 := ir.ParseEndpoint(e.From)
		if ok1 && ok2 && toEp.Node == cid && toEp.Direction == "in" {
			add(fromEp.Node)
		}
	}
	for _, a := range c.After {
		add(a)
	}
	return out
}

// Order returns child IDs topologically ordered so each child runs after
// every sibling it depends on, preserving n.ChildOrder() for tie-breaking.
func Order(n *ir.Node) ([]string, error) {
	if n == nil || n.Body.Kind != ir.BodyGraph {
		return nil, fmt.Errorf("node is not a graph")
	}
	order := n.ChildOrder()
	for _, cid := range order {
		for _, dep := range ChildNeeds(n, cid) {
			if _, ok := n.Body.Nodes[dep]; !ok {
				return nil, fmt.Errorf("child %s needs %s, which isn't a child", cid, dep)
			}
			if dep == cid {
				return nil, fmt.Errorf("child %s needs itself", cid)
			}
		}
	}
	done := map[string]bool{}
	out := make([]string, 0, len(order))
	for len(out) < len(order) {
		progressed := false
		for _, cid := range order {
			if done[cid] {
				continue
			}
			ready := true
			for _, dep := range ChildNeeds(n, cid) {
				ready = ready && done[dep]
			}
			if ready {
				done[cid] = true
				out = append(out, cid)
				progressed = true
				break
			}
		}
		if !progressed {
			var stuck []string
			for _, cid := range order {
				if !done[cid] {
					stuck = append(stuck, cid)
				}
			}
			return nil, fmt.Errorf("children %s need each other in a cycle", strings.Join(stuck, ", "))
		}
	}
	return out, nil
}

// ScriptsOnly reports whether n is a flat script-only flow whose children are
// all inline leaf scripts with no when, gates, forEach, or socket overrides.
func ScriptsOnly(n *ir.Node) bool {
	if n == nil || n.Body.Kind != ir.BodyGraph {
		return false
	}
	if len(n.Gates) > 0 || len(n.When) > 0 || len(n.Body.React) > 0 {
		return false
	}
	for _, cid := range n.ChildOrder() {
		c := n.Body.Nodes[cid]
		if c.ForEach != nil || len(c.When) > 0 || len(c.Gates) > 0 || len(c.Bind) > 0 || len(c.Tighten) > 0 || len(c.Values) > 0 || c.Socket != "" {
			return false
		}
		if c.Inline == nil || c.Inline.Body.Kind != ir.BodyLeaf || c.Inline.Body.Carrier == nil {
			return false
		}
		if c.Inline.Body.Carrier.Kind != RunScript || c.Inline.Body.Carrier.Ref == "" {
			return false
		}
		if len(c.Inline.When) > 0 || len(c.Inline.Gates) > 0 {
			return false
		}
	}
	return true
}

// ScriptPath returns the canonical script path for a child node ID.
func ScriptPath(id string) string { return "steps/" + id + ".star" }

// StepTemplate generates a starter Starlark step script for childID.
func StepTemplate(id, title string, inputNames []string) string {
	var b strings.Builder
	if title == "" {
		title = id
	}
	b.WriteString(`"""` + strings.ReplaceAll(title, `"""`, `'''`) + `."""` + "\n\n")
	b.WriteString("def run(ctx):\n")
	if len(inputNames) == 0 {
		b.WriteString("    # This step takes nothing yet. Wire inputs in flow.yaml and\n")
		b.WriteString("    # read them from ctx[\"inputs\"]. What run returns is this step's output.\n")
		b.WriteString("    return None\n")
		return b.String()
	}
	b.WriteString("    # What run returns is this step's output, which later steps may take.\n")
	for _, n := range inputNames {
		b.WriteString("    " + n + " = ctx[\"inputs\"][" + strconv.Quote(n) + "]\n")
	}
	b.WriteString("    return " + inputNames[0] + "\n")
	return b.String()
}

func childInputNames(n *ir.Node, cid string) []string {
	var names []string
	if c, ok := n.Body.Nodes[cid]; ok && c.Inline != nil {
		for _, p := range c.Inline.Ports.In {
			if !contains(names, p.Name) {
				names = append(names, p.Name)
			}
		}
	}
	for _, e := range n.Body.Edges {
		if toEp, ok := ir.ParseEndpoint(e.To); ok && toEp.Node == cid && toEp.Direction == "in" {
			if !contains(names, toEp.Port) {
				names = append(names, toEp.Port)
			}
		}
	}
	return names
}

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

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
