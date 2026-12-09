package flow

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/craggy-io/graph-services/ir"
)

// Program is the Starlark a host runs for the bundle, as FileName, with
// Modules loadable.
//
// For a canonical flow.yaml definition whose children are all scripts run once
// (ScriptsOnly), Program loads each child's script and hands Lib's runner
// the steps in topological Order with the wired sources each takes.
func (b Bundle) Program() (string, error) {
	if !b.IsDefinition() {
		src, ok := b[FileName]
		if !ok {
			return "", fmt.Errorf("flow: the flow has neither %s nor %s", DefinitionFile, FileName)
		}
		return src, nil
	}
	n, err := b.Definition()
	if err != nil {
		return "", err
	}
	if !ScriptsOnly(n) {
		return "", fmt.Errorf("flow: %s has steps that aren't scripts, repeat, or wait at a gate: a host runs it a step at a time", DefinitionFile)
	}
	order, err := Order(n)
	if err != nil {
		return "", fmt.Errorf("%s: %w", DefinitionFile, err)
	}
	var w strings.Builder
	w.WriteString("# Made from " + DefinitionFile + " for this run. Edit the definition or a step's script, never this.\n")
	w.WriteString("load(" + quote(Module) + ", \"flow\")\n")
	for i, cid := range order {
		c := n.Body.Nodes[cid]
		ref := c.Inline.Body.Carrier.Ref
		if _, ok := b[ref]; !ok {
			return "", fmt.Errorf("%s: step %s's script %s doesn't exist", DefinitionFile, cid, ref)
		}
		w.WriteString("load(" + quote(ref) + ", " + scriptAlias(i) + " = \"run\")\n")
	}
	w.WriteString("\nPLAN = [\n")
	for _, cid := range order {
		c := n.Body.Nodes[cid]
		pairs := planInputs(b, n, cid)
		w.WriteString(indentUnit + "{\"id\": " + quote(cid) + ", \"title\": " + quote(c.Inline.Title) + ", \"inputs\": [" + strings.Join(pairs, ", ") + "]},\n")
	}
	w.WriteString("]\n\ndef run(ctx):\n    return flow.run_pipeline(ctx, PLAN, {")
	for i, cid := range order {
		if i > 0 {
			w.WriteString(", ")
		}
		w.WriteString(quote(cid) + ": " + scriptAlias(i))
	}
	w.WriteString("})\n")
	return w.String(), nil
}

func planInputs(b Bundle, n *ir.Node, cid string) []string {
	var pairs []string
	for _, e := range n.Body.Edges {
		toEp, ok1 := ir.ParseEndpoint(e.To)
		fromEp, ok2 := ir.ParseEndpoint(e.From)
		if !ok1 || !ok2 || toEp.Node != cid || toEp.Direction != "in" {
			continue
		}
		src := edgePlanSource(b, n, fromEp)
		pairs = append(pairs, "["+quote(toEp.Port)+", "+quote(src)+"]")
	}
	return pairs
}

func edgePlanSource(b Bundle, n *ir.Node, fromEp ir.Endpoint) string {
	if fromEp.Node == "self" {
		return InputSource + fromEp.Port
	}
	srcChild, ok := n.Body.Nodes[fromEp.Node]
	if ok && srcChild.Inline != nil && len(srcChild.Inline.Ports.Out) <= 1 {
		car := ChildCarrier(srcChild)
		if car != nil && car.Kind == RunScript {
			if fs, isStep := ScriptStep(car.Ref, b[car.Ref]); isStep && fs.Kind == "for_each" {
				return fromEp.Node + "." + fromEp.Port
			}
		}
		return fromEp.Node
	}
	return fromEp.Node + "." + fromEp.Port
}

func scriptAlias(i int) string { return "_step_" + strconv.Itoa(i) }
