// Package flow is what a flow (core.flow@1) is: a bundle of files whose
// flow.yaml declares a canonical graph node (graph-services ir.Node) with
// ports, sockets, context, gates, limits, and child nodes/edges, with Starlark
// step scripts run through @craggy/flow.star. The package reads, edits, checks,
// and describes flows; hosts run them (docs/flow.md).
package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// FileName is the name a host runs Program as.
const FileName = "pipeline.star"

// Module is what a flow script loads Lib as.
const Module = "@craggy/flow.star"

// InputsFile holds a test run's inputs: {"<input>": [rows...]}.
const InputsFile = "testdata/inputs.json"

// Bundle is a flow's files, by path: flow.yaml and steps/*.star,
// prompts/*.md, schemas/*.json, lib/*.star, testdata/*, bundle.yaml.
type Bundle map[string]string

// Limits on a bundle.
const (
	MaxFiles     = 200
	MaxFileBytes = 256 << 10
)

// Digest is the bundle's content address: a SHA-256 over its paths and
// files in path order. Two bundles with the same files have the same digest.
func (b Bundle) Digest() string {
	h := sha256.New()
	for _, p := range b.Paths() {
		fmt.Fprintf(h, "%d:%s%d:", len(p), p, len(b[p]))
		h.Write([]byte(b[p]))
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Paths lists the files in order.
func (b Bundle) Paths() []string {
	out := make([]string, 0, len(b))
	for p := range b {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// ReadDir reads a folder as a bundle, with / paths and \n line ends,
// leaving out every file or folder whose name starts with a dot.
func ReadDir(dir string) (Bundle, error) {
	b := Bundle{}
	err := filepath.WalkDir(dir, func(at string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if at != dir && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, at)
		if err != nil {
			return err
		}
		if len(b) >= MaxFiles {
			return fmt.Errorf("flow: a flow holds at most %d files", MaxFiles)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > MaxFileBytes {
			return fmt.Errorf("flow: %s is over %d bytes", filepath.ToSlash(rel), MaxFileBytes)
		}
		raw, err := os.ReadFile(at)
		if err != nil {
			return err
		}
		b[filepath.ToSlash(rel)] = strings.ReplaceAll(string(raw), "\r\n", "\n")
		return nil
	})
	return b, err
}

// Flow is what a run does: every file but testdata/, so adding or
// recording tests doesn't change it.
func (b Bundle) Flow() Bundle {
	out := make(Bundle, len(b))
	for k, v := range b {
		if !strings.HasPrefix(k, "testdata/") {
			out[k] = v
		}
	}
	return out
}

// Clone copies a bundle.
func (b Bundle) Clone() Bundle {
	out := make(Bundle, len(b))
	for k, v := range b {
		out[k] = v
	}
	return out
}

// CheckPath refuses a path that escapes the bundle or names a hidden file.
func CheckPath(p string) error {
	if p == "" || strings.ContainsAny(p, "\\\x00:") || strings.HasPrefix(p, "/") || path.Clean(p) != p || strings.HasPrefix(p, "..") {
		return fmt.Errorf("bad file path %q", p)
	}
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return fmt.Errorf("bad file path %q", p)
		}
	}
	return nil
}

// Input is a named source a flow declares: rows of a craggy-data
// dataset, or one value the run is given, which has a Type and no Dataset.
type Input struct {
	// Type is empty for a dataset, else one of ValueTypes.
	Type    string         `json:"type,omitempty"`
	Label   string         `json:"label,omitempty"`
	Default any            `json:"default,omitempty"`
	Dataset string         `json:"dataset,omitempty"`
	Key     string         `json:"key,omitempty"`
	Where   string         `json:"where,omitempty"`
	Recipe  string         `json:"recipe,omitempty"`
	Params  map[string]any `json:"params,omitempty"`
	Limit   int64          `json:"limit,omitempty"`
}

// ValueTypes are the types of a value input: what the run is given, and the
// picker a form shows for it.
var ValueTypes = []string{"text", "number", "bool", "lab", "artifact", "artifacts", "json"}

// IsValue reports an input that is one value, not a dataset's rows.
func (in Input) IsValue() bool { return in.Type != "" }

// PreviousPrefix starts the dataset of an input that reads the flow's own
// previous output: "previous:works" is the rows of collection works
// (datasets/works.jsonl) in the pack of the same flow's most recent
// successful full run, for the same owner. The host keeps that record; a
// first run, or a pack without the collection, reads no rows, not an
// error, and a sample reads the same previous full pack a full run would.
// A host pins which pack it read in the run's lineage (its number and
// digest, or "none").
const PreviousPrefix = "previous:"

// Previous is the collection a previous-pack input reads, and whether the
// input is one.
func (in Input) Previous() (string, bool) {
	if in.IsValue() {
		return "", false
	}
	return strings.CutPrefix(in.Dataset, PreviousPrefix)
}

// PreviousNone is a previous-pack pin's digest when there was no pack to read.
const PreviousNone = "none"

// Header summarizes a flow's title, description, inputs, and required capabilities.
type Header struct {
	Title       string           `json:"title"`
	Description string           `json:"description,omitempty"`
	Inputs      map[string]Input `json:"inputs"`
	InputOrder  []string         `json:"inputOrder"`
	Requires    []string         `json:"requires"`
}
