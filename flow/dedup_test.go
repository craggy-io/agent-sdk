package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	starjson "go.starlark.net/lib/json"
	"go.starlark.net/starlark"
	"go.starlark.net/syntax"

	"github.com/craggy-io/agent-sdk/flow"
)

// worksBundle dedups this run's works against the previous run's: a
// previous-pack input wired beside a craggy-data one.
func worksBundle(step string) flow.Bundle {
	return flow.Bundle{
		flow.DefinitionFile: `kind: core.flow@1
title: Radar
ports:
  in: [{name: works, type: dataset.rows}, {name: before, type: dataset.rows}]
meta:
  inputs:
    works: {dataset: openalex/works, key: id}
    before: {dataset: "previous:works", key: id}
body:
  kind: graph
  nodes:
    merge:
      node:
        kind: graph.node@1
        title: Merge duplicates
        ports:
          in: [{name: works, type: dataset.rows}, {name: before, type: dataset.rows}]
          out: [{name: merged, type: json}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/merge.star}
  edges:
    - {from: self.in.works, to: merge.in.works}
    - {from: self.in.before, to: merge.in.before}
`,
		"steps/merge.star": "load(\"@craggy/flow.star\", \"flow\")\ndef run(ctx):\n    return flow.step(ctx, " + step + ")\n",
	}
}

func asJSON(t *testing.T, v starlark.Value) []map[string]any {
	t.Helper()
	enc, err := starlark.Call(&starlark.Thread{}, starjson.Module.Members["encode"], starlark.Tuple{v}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal([]byte(enc.(starlark.String)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDedupStepMergesByKeysTextAndPrior(t *testing.T) {
	b := worksBundle(`flow.dedup(id = "merge", over = "works", out = "merged", keys = "doi, arxiv", text = "title", prior = "before")`)
	if probs := flow.Validate(b, flow.Env{SourceOnly: true, Dataset: func(string) bool { return false }}); len(probs) != 1 || !strings.Contains(probs[0].Message, "openalex/works") {
		// The craggy-data input is unknown to this Env; the previous one is accepted.
		t.Fatalf("problems: %v", probs)
	}
	// The run hands what the step made to a capability, to read it back.
	b["steps/merge.star"] = strings.Replace(b["steps/merge.star"], "    return flow.step(ctx, ", "    out = flow.step(ctx, ", 1) + "    call(\"test.capture@1\", rows = out)\n    return out\n"
	inputs := map[string]any{
		"works": []any{
			map[string]any{"id": "w1", "doi": "https://doi.org/10.1/ABC", "title": "Attention Is All You Need", "_key": "w1"},
			map[string]any{"id": "w2", "doi": "10.1/abc", "title": "something else", "_key": "w2"},
			map[string]any{"id": "w3", "arxiv": "2101.00001v2", "title": "Deep Nets!", "_key": "w3"},
			map[string]any{"id": "w4", "arxiv": "arXiv:2101.00001", "_key": "w4"},
			map[string]any{"id": "w5", "title": "  deep   nets ", "_key": "w5"},
			map[string]any{"id": "w6", "title": "Brand new", "_key": "w6"},
			map[string]any{"id": "w7", "doi": "10.9/old", "_key": "w7"},
		},
		"before": []any{
			map[string]any{"id": "p1", "doi": "10.9/OLD", "cluster": "doi:10.9/old-first", "_key": "p1"},
			map[string]any{"id": "p2", "title": "Never seen again", "cluster": "doi:10.1/abc", "_key": "p2"},
		},
	}
	calls, _, _ := run(t, b, inputs, func(c called) any { return nil })
	if len(calls) != 1 || calls[0].Ref != "test.capture@1" {
		t.Fatalf("calls %+v", calls)
	}
	var got []map[string]any
	for _, r := range calls[0].Args["rows"].([]any) {
		got = append(got, r.(map[string]any))
	}
	type brief struct {
		ID, Cluster string
		Members     []any
		New         bool
	}
	var briefs []brief
	for _, r := range got {
		briefs = append(briefs, brief{r["id"].(string), r["cluster"].(string), r["members"].([]any), r["new"].(bool)})
	}
	want := []brief{
		// doi:10.1/abc is held by an unmatched prior cluster, so the
		// derived id takes a suffix rather than claim it.
		{"w1", "doi:10.1/abc~2", []any{"https://doi.org/10.1/ABC", "10.1/abc"}, true},
		{"w3", "arxiv:2101.00001", []any{"2101.00001v2", "arXiv:2101.00001", "w5"}, true},
		{"w6", "text:" + textHash(t, "brand new"), []any{"w6"}, true},
		{"w7", "doi:10.9/old-first", []any{"10.9/old"}, false},
	}
	if !reflect.DeepEqual(briefs, want) {
		t.Fatalf("got  %+v\nwant %+v", briefs, want)
	}
	if keys := got[1]["_keys"]; !reflect.DeepEqual(keys, []any{"w3", "w4", "w5"}) {
		t.Errorf("_keys = %v", keys)
	}
	if got[0]["title"] != "Attention Is All You Need" {
		t.Errorf("a cluster carries its first row's fields: %v", got[0])
	}
}

// textHash is the id a text-only cluster takes, read back through a run
// so the test doesn't restate the hash.
func textHash(t *testing.T, text string) string {
	t.Helper()
	out, err := starlark.Call(&starlark.Thread{}, flow.DedupModule.Members["clusters"], starlark.Tuple{listOf(map[string]any{"t": text})}, []starlark.Tuple{{starlark.String("text"), starlark.String("t")}})
	if err != nil {
		t.Fatal(err)
	}
	id := asJSON(t, out)[0]["cluster"].(string)
	return strings.TrimPrefix(id, "text:")
}

func listOf(rows ...map[string]any) starlark.Value {
	raw, _ := json.Marshal(rows)
	v, err := starlark.Call(&starlark.Thread{}, starjson.Module.Members["decode"], starlark.Tuple{starlark.String(raw)}, nil)
	if err != nil {
		panic(err)
	}
	return v
}

func clusters(t *testing.T, rows, prior starlark.Value, kw map[string]starlark.Value) ([]map[string]any, error) {
	t.Helper()
	var kwargs []starlark.Tuple
	for _, k := range []string{"keys", "text", "vector", "threshold"} {
		if v, ok := kw[k]; ok {
			kwargs = append(kwargs, starlark.Tuple{starlark.String(k), v})
		}
	}
	out, err := starlark.Call(&starlark.Thread{}, flow.DedupModule.Members["clusters"], starlark.Tuple{rows, prior}, kwargs)
	if err != nil {
		return nil, err
	}
	return asJSON(t, out), nil
}

// Vectors join by cosine, transitively, and a new row near a prior one
// takes its cluster; prior rows are never emitted.
func TestDedupVectors(t *testing.T) {
	rows := listOf(
		map[string]any{"id": "a", "v": []any{1.0, 0.0}},
		map[string]any{"id": "b", "v": []any{0.96, 0.28}}, // cos(a,b) = 0.96
		map[string]any{"id": "c", "v": []any{0.8, 0.6}},   // cos(b,c) = 0.936, cos(a,c) = 0.8
		map[string]any{"id": "d", "v": []any{0.0, 1.0}},   // near the prior
		map[string]any{"id": "e", "v": []any{-1.0, 0.0}},  // alone
		map[string]any{"id": "f"},                         // no vector: alone
	)
	prior := listOf(map[string]any{"id": "p", "v": []any{0.1, 0.99}, "cluster": "keep-me"})
	got, err := clusters(t, rows, prior, map[string]starlark.Value{"vector": starlark.String("v"), "threshold": starlark.Float(0.93)})
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r["id"].(string)+"="+r["cluster"].(string))
		if _, ok := r["v"]; !ok && r["id"] != "f" {
			t.Errorf("%v lost its fields", r)
		}
	}
	if len(got) != 4 || got[0]["id"] != "a" || len(got[0]["members"].([]any)) != 3 || got[1]["cluster"] != "keep-me" || got[1]["new"] != false || got[2]["id"] != "e" || got[3]["id"] != "f" {
		t.Fatalf("clusters: %v", ids)
	}
	// A row-hash id for rows with no keys or text, and distinct.
	if !strings.HasPrefix(got[2]["cluster"].(string), "row:") || got[2]["cluster"] == got[3]["cluster"] {
		t.Errorf("ids %v", ids)
	}
	// Mixed dimensions are refused.
	if _, err := clusters(t, listOf(map[string]any{"v": []any{1.0}}, map[string]any{"v": []any{1.0, 0.0}}), starlark.None, map[string]starlark.Value{"vector": starlark.String("v")}); err == nil || !strings.Contains(err.Error(), "embed every row with one model") {
		t.Errorf("mixed dimensions: %v", err)
	}
}

// Over the pair bound a vector dedup refuses; keys alone have no bound.
func TestDedupVectorBound(t *testing.T) {
	big := make([]map[string]any, 5001)
	for i := range big {
		big[i] = map[string]any{"id": i, "v": []any{1.0}}
	}
	rows := listOf(big...)
	if _, err := clusters(t, rows, starlark.None, map[string]starlark.Value{"vector": starlark.String("v")}); err == nil || !strings.Contains(err.Error(), "vector comparisons") {
		t.Fatalf("over the bound: %v", err)
	}
	got, err := clusters(t, rows, starlark.None, map[string]starlark.Value{"keys": starlark.String("id")})
	if err != nil || len(got) != 5001 || got[7]["cluster"] != "id:7" {
		t.Fatalf("keys over many rows: %v, %d", err, len(got))
	}
}

// Identical runs give identical output: the order is the rows' and the
// ids are derived, never random.
func TestDedupIsDeterministic(t *testing.T) {
	rows := []map[string]any{{"t": "B"}, {"t": "a"}, {"t": "b"}, {"x": 1}, {"x": 1}}
	first, err := clusters(t, listOf(rows...), starlark.None, map[string]starlark.Value{"text": starlark.String("t")})
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		again, _ := clusters(t, listOf(rows...), starlark.None, map[string]starlark.Value{"text": starlark.String("t")})
		if !reflect.DeepEqual(first, again) {
			t.Fatalf("%v != %v", first, again)
		}
	}
	if len(first) != 4 || first[2]["cluster"] == first[3]["cluster"] || !strings.HasSuffix(first[3]["cluster"].(string), "~2") {
		t.Fatalf("got %v", first)
	}
}

func TestNormalizeKeyAndText(t *testing.T) {
	for in, want := range map[string]string{
		" https://doi.org/10.1000/XYZ ":          "10.1000/xyz",
		"http://dx.doi.org/10.1/a":               "10.1/a",
		"doi:10.1/A":                             "10.1/a",
		"2101.00001v3":                           "2101.00001",
		"https://arxiv.org/abs/2101.00001v1":     "2101.00001",
		"https://arxiv.org/pdf/2101.00001v2.pdf": "2101.00001",
		"hep-th/9901001v2":                       "hep-th/9901001",
		"math.AG/0101001v1":                      "math.ag/0101001",
		"version-v2":                             "version-v2",
		"":                                       "",
	} {
		if got := flow.NormalizeKey(in); got != want {
			t.Errorf("NormalizeKey(%q) = %q, want %q", in, got, want)
		}
	}
	if got := flow.NormalizeText("  Deep--Learning: a  Survey!\n"); got != "deep learning a survey" {
		t.Errorf("NormalizeText = %q", got)
	}
}

func TestDedupValidation(t *testing.T) {
	for step, want := range map[string]string{
		`flow.dedup(id = "merge", over = "works")`:                                "needs keys, text or vector",
		`flow.dedup(id = "merge", over = "works", vector = "e", threshold = 1.5)`: "at most 1",
		`flow.dedup(id = "merge", over = "works", keys = "doi", prior = "nope")`:  "reads nope",
	} {
		probs := flow.Validate(worksBundle(step), flow.Env{SourceOnly: true})
		found := false
		for _, p := range probs {
			found = found || strings.Contains(p.Message, want)
		}
		if !found {
			t.Errorf("%s: want %q in %v", step, want, probs)
		}
	}
	// A previous-pack input names a collection.
	b := worksBundle(`flow.dedup(id = "merge", over = "works", keys = "doi")`)
	b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `"previous:works"`, `"previous:Works/x"`, 1)
	probs := flow.Validate(b, flow.Env{SourceOnly: true})
	if len(probs) != 1 || !strings.Contains(probs[0].Message, "previous pack's collection") {
		t.Fatalf("problems: %v", probs)
	}
}

func TestInputPrevious(t *testing.T) {
	if c, ok := (flow.Input{Dataset: "previous:works", Key: "id"}).Previous(); !ok || c != "works" {
		t.Errorf("Previous = %q %v", c, ok)
	}
	if _, ok := (flow.Input{Dataset: "openalex/works"}).Previous(); ok {
		t.Error("a craggy-data input read as previous")
	}
	if _, ok := (flow.Input{Type: "text", Dataset: "previous:x"}).Previous(); ok {
		t.Error("a value input read as previous")
	}
	// An earlier pack, named after the collection.
	if in := (flow.Input{Dataset: "previous:works@5"}); in.PreviousAt() != 5 {
		t.Errorf("PreviousAt = %d", in.PreviousAt())
	} else if c, ok := in.Previous(); !ok || c != "works" {
		t.Errorf("Previous = %q %v", c, ok)
	}
	for ds, want := range map[string]int{"previous:works": 0, "previous:works@0": -1, "previous:works@05": -1, "previous:works@x": -1, "openalex/works@5": 0} {
		if got := (flow.Input{Dataset: ds}).PreviousAt(); got != want {
			t.Errorf("%s: PreviousAt = %d, want %d", ds, got, want)
		}
	}
	b := worksBundle(`flow.dedup(id = "merge", over = "works", keys = "doi")`)
	b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `"previous:works"`, `"previous:works@3"`, 1)
	if probs := flow.Validate(b, flow.Env{SourceOnly: true}); len(probs) != 0 {
		t.Errorf("an earlier pack: %v", probs)
	}
	b[flow.DefinitionFile] = strings.Replace(b[flow.DefinitionFile], `"previous:works@3"`, `"previous:works@last"`, 1)
	if probs := flow.Validate(b, flow.Env{SourceOnly: true}); len(probs) != 1 || !strings.Contains(probs[0].Message, "pack's number") {
		t.Errorf("a bad pack: %v", probs)
	}
}

func TestReadDatasetRows(t *testing.T) {
	rows, err := flow.ReadDatasetRows(strings.NewReader("{\"id\":\"a\",\"n\":12345678901234567890}\n\n{\"id\":\"b\"}"), 1<<20)
	if err != nil || len(rows) != 2 || rows[1]["id"] != "b" || rows[0]["n"].(json.Number).String() != "12345678901234567890" {
		t.Fatalf("rows %v, %v", rows, err)
	}
	if _, err := flow.ReadDatasetRows(strings.NewReader(`{"id":"a"}`+"\n"+`{"id":"b"}`), 12); err == nil || !strings.Contains(err.Error(), "over 12 bytes") {
		t.Errorf("over the limit: %v", err)
	}
	if _, err := flow.ReadDatasetRows(strings.NewReader("[1]\n"), 100); err == nil {
		t.Error("a row that isn't an object passed")
	}
	if rows, err := flow.ReadDatasetRows(strings.NewReader(""), 100); err != nil || len(rows) != 0 {
		t.Errorf("empty: %v %v", rows, err)
	}
}

// dedup.nearest answers each vector's closest against, by cosine, in Go.
func TestDedupNearest(t *testing.T) {
	src := `
r1 = dedup.nearest([[1.0, 0.0], [0.0, 2.0], [0.0, 0.0]], [[0.6, 0.8], [3.0, 0.0], [-1.0, 0.0]], k = 2)
r2 = dedup.nearest([[1.0, 0.0]], [])
`
	g, err := starlark.ExecFileOptions(&syntax.FileOptions{}, &starlark.Thread{}, "t.star", src, flow.Builtins())
	if err != nil {
		t.Fatal(err)
	}
	if got := g["r1"].String(); got != "[[(1, 1.0), (0, 0.6)], [(0, 0.8), (1, 0.0)], []]" {
		t.Errorf("nearest %s", got)
	}
	if got := g["r2"].String(); got != "[[]]" {
		t.Errorf("against none %s", got)
	}
}
