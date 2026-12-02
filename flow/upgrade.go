package flow

import (
	"fmt"
	"strings"
)

// ProgramScript is where Upgrade keeps a legacy pipeline.star it can't
// split into steps: the whole program, run as one script step.
const ProgramScript = "steps/program.star"

// Upgrade is the one place the formats flows replaced are read: it turns
// a pipeline's bundle into a flow's, and a flow.yaml written before the
// common form (no kind, and each step's carrier beside its other fields)
// into one written in it. pipeline.yaml is such a flow.yaml (every field
// it has means the same), so it is read so and renamed. A legacy
// pipeline.star is translated into a step per flow step (Translate) when
// that can be done faithfully, and otherwise kept whole as the script of
// a flow's one step, which runs it as it was written. A bundle that is
// already a flow is returned unchanged. Note says what was done, for the
// record a migration keeps; it is empty when nothing was.
func Upgrade(b Bundle) (out Bundle, note string, err error) {
	if _, ok := b[DefinitionFile]; ok {
		for _, old := range []string{LegacyDefinitionFile, FileName} {
			if _, both := b[old]; both {
				return nil, "", fmt.Errorf("flow: the bundle has both %s and %s", DefinitionFile, old)
			}
		}
		if !inOldForm(b[DefinitionFile]) {
			return b, "", nil
		}
		d, err := readDefinition([]byte(b[DefinitionFile]), true)
		if err != nil {
			return nil, "", err
		}
		out = b.Clone()
		out[DefinitionFile] = d.Render()
		return out, "flow.yaml says its kind and each step's carrier", nil
	}
	if text, ok := b[LegacyDefinitionFile]; ok {
		if _, both := b[FileName]; both {
			return nil, "", fmt.Errorf("flow: the bundle has both %s and %s", LegacyDefinitionFile, FileName)
		}
		d, err := readDefinitionAs([]byte(text), LegacyDefinitionFile)
		if err != nil {
			return nil, "", err
		}
		out = b.Clone()
		delete(out, LegacyDefinitionFile)
		out[DefinitionFile] = d.Render()
		return out, "pipeline.yaml became flow.yaml", nil
	}
	src, ok := b[FileName]
	if !ok {
		return nil, "", fmt.Errorf("flow: the bundle has none of %s, %s or %s", DefinitionFile, LegacyDefinitionFile, FileName)
	}
	t := Translate(b)
	if t.Translated {
		return t.Bundle, fmt.Sprintf("pipeline.star became flow.yaml with %d steps", t.Steps), nil
	}
	h, err := ReadHeader([]byte(src))
	if err != nil {
		return nil, "", fmt.Errorf("flow: %s can't be read, so it can't become a flow: %v", FileName, err)
	}
	out = b.Clone()
	delete(out, FileName)
	out[ProgramScript] = src
	d := &Definition{Title: h.Title, Description: h.Description, Inputs: h.Inputs, InputOrder: h.InputOrder,
		Requires: h.Requires}
	if d.Inputs == nil {
		d.Inputs = map[string]Input{}
	}
	if d.Requires == nil {
		d.Requires = []string{}
	}
	step := StepDef{ID: "program", Title: h.Title, Carrier: Carrier{Script: ProgramScript}, Inputs: map[string]string{}}
	for _, name := range orderOf(h.InputOrder, h.Inputs) {
		step.Inputs[name] = InputSource + name
		step.InputOrder = append(step.InputOrder, name)
	}
	d.Steps = []StepDef{step}
	d.Outputs, d.OutputOrder = map[string]string{"result": "program"}, []string{"result"}
	out[DefinitionFile] = d.Render()
	return out, "pipeline.star runs whole as the script of one step (" + strings.TrimSuffix(t.Reason, ".") + ")", nil
}

// IsLegacy reports a bundle written in a format flows replaced.
func IsLegacy(b Bundle) bool {
	if text, ok := b[DefinitionFile]; ok {
		return inOldForm(text)
	}
	_, yaml := b[LegacyDefinitionFile]
	_, star := b[FileName]
	return yaml || star
}

// inOldForm reports a flow.yaml written before the common form: one that
// reads only as such.
func inOldForm(text string) bool {
	if _, err := ReadDefinition([]byte(text)); err == nil {
		return false
	}
	_, err := readDefinition([]byte(text), true)
	return err == nil
}

func readDefinitionAs(src []byte, file string) (*Definition, error) {
	d, err := readDefinition(src, true)
	if err != nil {
		return nil, fmt.Errorf("%s", strings.Replace(err.Error(), DefinitionFile, file, 1))
	}
	return d, nil
}
