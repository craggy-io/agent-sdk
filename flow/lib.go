package flow

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// Lib is the Starlark library every flow loads as Module: the runner
// of a definition's steps (flow.run_pipeline, which Program calls), a
// function per flow step kind, and flow.step, which runs one flow step in a
// step's script. Its steps call capabilities
// with the host's call(ref, **args) built-in and report progress with
// print() lines that ReadEvent reads. It also needs Builtins (struct, json,
// base64 and dedup) among the host's built-ins.
//
//go:embed flow.star
var Lib string

// EventPrefix starts each progress line Lib prints.
const EventPrefix = "flow:"

// Event is one progress line: a step starting (Step, with Item and Keys
// inside a For each) or done (Done, with the Count it made).
type Event struct {
	Step string `json:"step,omitempty"`
	Item *int   `json:"item,omitempty"`
	// Items is the outer-to-inner item path; Item remains the immediate index.
	Items []int    `json:"items,omitempty"`
	Keys  []string `json:"keys,omitempty"`
	Done  string   `json:"done,omitempty"`
	Count int      `json:"count,omitempty"`
}

// ReadEvent reads a line a run printed; ok is false for any other line.
func ReadEvent(line string) (Event, bool) {
	raw, ok := strings.CutPrefix(line, EventPrefix)
	if !ok {
		return Event{}, false
	}
	var ev Event
	if json.Unmarshal([]byte(raw), &ev) != nil {
		return Event{}, false
	}
	return ev, true
}

// Modules are the files a run loads: Lib as Module and the bundle's own
// .star files (each step's script among them) but pipeline.star.
func (b Bundle) Modules() map[string]string {
	out := map[string]string{Module: Lib}
	for p, text := range b {
		if strings.HasSuffix(p, ".star") && p != FileName {
			out[p] = text
		}
	}
	return out
}

// TestInputs are a test run's dataset inputs, from InputsFile, in the order
// the header declares them and keyed (Keyed). Value inputs are the run's
// to give (Values).
func TestInputs(b Bundle, h Header) (map[string][]map[string]any, error) {
	out := map[string][]map[string]any{}
	datasets := false
	for _, name := range h.InputOrder {
		datasets = datasets || !h.Inputs[name].IsValue()
	}
	if !datasets {
		return out, nil
	}
	text, ok := b[InputsFile]
	if !ok {
		return nil, fmt.Errorf("flow: the pipeline has no %s", InputsFile)
	}
	var td map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &td); err != nil {
		return nil, fmt.Errorf("flow: %s: %w", InputsFile, err)
	}
	for _, name := range h.InputOrder {
		in := h.Inputs[name]
		if in.IsValue() {
			continue
		}
		var rows []map[string]any
		if raw, ok := td[name]; ok {
			if err := json.Unmarshal(raw, &rows); err != nil {
				return nil, fmt.Errorf("flow: %s: %s: %w", InputsFile, name, err)
			}
		}
		out[name] = Keyed(rows, in.Key)
	}
	return out, nil
}

// Values are a run's value inputs (flow.param): what it was given, else
// each input's default. A value input with neither is an error, and so is
// a value given for no value input.
func Values(h Header, given map[string]any) (map[string]any, error) {
	out := map[string]any{}
	for name, v := range given {
		if in, ok := h.Inputs[name]; !ok || !in.IsValue() {
			return nil, fmt.Errorf("flow: %s isn't a value input of this pipeline", name)
		}
		out[name] = v
	}
	for _, name := range h.InputOrder {
		in := h.Inputs[name]
		if _, ok := out[name]; ok || !in.IsValue() {
			continue
		}
		if in.Default == nil {
			return nil, fmt.Errorf("flow: the run needs a value for %s", name)
		}
		out[name] = in.Default
	}
	return out, nil
}

// Keyed is rows each marked with its key as _key, which Lib follows
// through every step for lineage.
func Keyed(rows []map[string]any, key string) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		cp := make(map[string]any, len(row)+1)
		for k, v := range row {
			cp[k] = v
		}
		cp["_key"] = fmt.Sprint(row[key])
		out = append(out, cp)
	}
	return out
}

// Check refuses an input whose key isn't a column name or whose filter is
// more than one expression: what a host checks before it builds a query.
func (in Input) Check() error {
	if !ident(in.Key) {
		return fmt.Errorf("bad key %q", in.Key)
	}
	if strings.Contains(in.Where, ";") {
		return fmt.Errorf("a filter is one expression")
	}
	if in.Since != nil {
		if !ident(in.Since.Param) || strings.Contains(in.Since.Param, "-") {
			return fmt.Errorf("since: bad parameter name %q", in.Since.Param)
		}
		if in.Since.Days < 0 {
			return fmt.Errorf("since: days can't be negative")
		}
		if _, ok := in.Previous(); ok {
			return fmt.Errorf("since: a previous pack's rows take no filter")
		}
	}
	return nil
}

// QuoteColumn is a key that passed Check as a column in a query: quoted,
// so a column named with a dash (craggy-data's rfcs keys on doc-id) reads
// as one name. BigQuery and SQLite both take the backticks.
func QuoteColumn(key string) string { return "`" + key + "`" }

// ident is a column name a key may be: letters, digits, underscores and,
// after the first, dashes, so it needs no escaping inside backticks.
func ident(s string) bool {
	for i, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && (r >= '0' && r <= '9' || r == '-')) {
			return false
		}
	}
	return s != ""
}
