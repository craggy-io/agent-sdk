package flow

import (
	"fmt"
	"strconv"
	"strings"
)

// Program is the Starlark a host runs for the bundle, as FileName, with
// Modules loadable.
//
// For a definition it is made from pipeline.yaml and never stored or
// edited: it loads each step's script and hands Lib's runner the steps in
// the order Order gives, with the sources each takes, so the run does
// exactly what the definition declares. For a legacy bundle it is
// pipeline.star as it was written: a pinned version or a run that resumes
// replays the program it began with.
func (b Bundle) Program() (string, error) {
	if !b.IsDefinition() {
		src, ok := b[FileName]
		if !ok {
			return "", fmt.Errorf("flow: the pipeline has neither %s nor %s", DefinitionFile, FileName)
		}
		return src, nil
	}
	d, err := b.Definition()
	if err != nil {
		return "", err
	}
	if !d.ScriptsOnly() {
		return "", fmt.Errorf("flow: %s has steps that aren't scripts, repeat, or wait at a gate: a host runs it a step at a time", DefinitionFile)
	}
	steps, err := d.Order()
	if err != nil {
		return "", fmt.Errorf("%s: %w", DefinitionFile, err)
	}
	var w strings.Builder
	w.WriteString("# Made from " + DefinitionFile + " for this run. Edit the definition or a step's script, never this.\n")
	w.WriteString("load(" + quote(Module) + ", \"flow\")\n")
	for i, s := range steps {
		if _, ok := b[s.Carrier.Script]; !ok {
			return "", fmt.Errorf("%s: step %s's script %s doesn't exist", DefinitionFile, s.ID, s.Carrier.Script)
		}
		w.WriteString("load(" + quote(s.Carrier.Script) + ", " + scriptAlias(i) + " = \"run\")\n")
	}
	w.WriteString("\nPLAN = [\n")
	for _, s := range steps {
		pairs := make([]string, 0, len(s.Inputs))
		for _, name := range orderOf(s.InputOrder, s.Inputs) {
			pairs = append(pairs, "["+quote(name)+", "+quote(s.Inputs[name])+"]")
		}
		w.WriteString(indentUnit + "{\"id\": " + quote(s.ID) + ", \"title\": " + quote(s.Title) + ", \"inputs\": [" + strings.Join(pairs, ", ") + "]},\n")
	}
	w.WriteString("]\n\ndef run(ctx):\n    return flow.run_pipeline(ctx, PLAN, {")
	for i, s := range steps {
		if i > 0 {
			w.WriteString(", ")
		}
		w.WriteString(quote(s.ID) + ": " + scriptAlias(i))
	}
	w.WriteString("})\n")
	return w.String(), nil
}

func scriptAlias(i int) string { return "_step_" + strconv.Itoa(i) }

// ScriptsOnly reports a flow whose steps are all scripts that run once
// with no when and no gates: the flows Program can make one program of.
func (d *Definition) ScriptsOnly() bool {
	for _, s := range d.Steps {
		if s.Kind() != RunScript || s.ForEach != "" || s.Each != nil || s.When != nil || len(s.Gates) > 0 || len(s.With) > 0 || len(s.Accepts) > 0 {
			return false
		}
	}
	return true
}
