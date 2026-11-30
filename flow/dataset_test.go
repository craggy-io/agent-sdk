package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/craggy-io/agent-sdk/flow"
)

const datasetSrc = `load("@craggy/flow.star", "flow")

pipeline(
    title = "Techniques",
    inputs = {"posts": flow.input("project-zero/posts", key = "slug")},
    requires = ["core.packs.write@1"],
)

STEPS = [
    flow.read(id = "posts", input = "posts"),
    flow.dataset(id = "save_ds", over = "posts", collection = "techniques", key = "slug", type = "notes.technique@1", fields = "slug:string, score:float", text = "slug"),
]

def run(ctx):
    return flow.run(ctx, STEPS)
`

func TestDatasetWritesRowsAndSchema(t *testing.T) {
	b := flow.Bundle{flow.FileName: datasetSrc}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	rows := flow.Keyed([]map[string]any{
		{"slug": "heap", "score": 0.9, "extra": "carried whole"},
		{"slug": "xml", "score": 1},
	}, "slug")
	written := map[string]string{}
	run(t, b, map[string]any{"posts": rows}, func(c called) any {
		written[c.Args["path"].(string)] = c.Args["text"].(string)
		return map[string]any{}
	})
	// A row is a whole record: undeclared fields ride along, the
	// run's _key bookkeeping doesn't.
	if got := written["datasets/techniques.jsonl"]; got != "{\"extra\":\"carried whole\",\"score\":0.9,\"slug\":\"heap\"}\n{\"score\":1,\"slug\":\"xml\"}\n" {
		t.Errorf("rows:\n%s", got)
	}
	cols, err := flow.ReadDatasetFiles(written)
	if err != nil {
		t.Fatal(err)
	}
	if len(cols) != 1 {
		t.Fatalf("%d collections", len(cols))
	}
	c := cols[0]
	if c.Type != "notes.technique@1" || c.Collection != "techniques" || c.Key != "slug" || c.Rows != 2 || c.File != "datasets/techniques.jsonl" {
		t.Errorf("collection: %+v", c)
	}
	if len(c.Fields) != 2 || c.Fields[0] != (flow.DatasetField{Name: "slug", Type: "string"}) || c.Fields[1] != (flow.DatasetField{Name: "score", Type: "float"}) {
		t.Errorf("fields: %+v", c.Fields)
	}
	if len(c.Text) != 1 || c.Text[0] != "slug" {
		t.Errorf("text: %v", c.Text)
	}
	if c.Order != 1 {
		t.Errorf("order: %d, want 1 (the step order)", c.Order)
	}
}

// The declared-schema vocabulary: index flags, aliases and the type
// title ride from the step into the collection's declaration, so a
// host can generate a dataset type field-for-field as declared.
func TestDatasetDeclaresIndexesAliasesAndTitle(t *testing.T) {
	// The key (slug) and the text field are row paths, not declared
	// fields, as in a craggy.dataset@1 type: declaring the fields
	// "cwe, score" under key slug is fine.
	src := strings.NewReplacer(
		`type = "notes.technique@1"`, `type = "notes.technique@1", type_title = "Technique notes"`,
		`fields = "slug:string, score:float"`, `fields = "cwe:string:index, score:float", aliases = "{\"cwe\": {\"path\": \"cwe\", \"pattern\": \"CWE-[0-9]+\"}, \"url\": \"url\"}"`,
	).Replace(datasetSrc)
	b := flow.Bundle{flow.FileName: src}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) > 0 {
		t.Fatalf("problems: %v", probs)
	}
	written := map[string]string{}
	run(t, b, map[string]any{"posts": flow.Keyed([]map[string]any{{"slug": "a", "score": 1, "cwe": "CWE-89", "nested": map[string]any{"x": 1}}}, "slug")}, func(c called) any {
		written[c.Args["path"].(string)] = c.Args["text"].(string)
		return map[string]any{}
	})
	if !strings.Contains(written["datasets/techniques.jsonl"], `"nested":{"x":1}`) {
		t.Errorf("a nested undeclared field was dropped:\n%s", written["datasets/techniques.jsonl"])
	}
	cols, err := flow.ReadDatasetFiles(written)
	if err != nil {
		t.Fatal(err)
	}
	c := cols[0]
	if c.TypeTitle != "Technique notes" || !c.Fields[0].Index || c.Fields[1].Index {
		t.Errorf("collection: %+v", c)
	}
	if len(c.Aliases) != 2 || c.Aliases[0] != (flow.DatasetAlias{Kind: "cwe", Path: "cwe", Pattern: "CWE-[0-9]+"}) || c.Aliases[1] != (flow.DatasetAlias{Kind: "url", Path: "url"}) {
		t.Errorf("aliases: %+v", c.Aliases)
	}
	for from, to := range map[string]string{
		`fields = "slug:string, score:float"`:                `fields = "slug:string:sorted"`,
		`text = "slug")`:                                     `text = "slug", aliases = "{\"cwe\": {\"pattern\": \"x\"}}")`,
		`fields = "slug:string, score:float", text = "slug"`: `fields = "slug:string, score:float", text = "slug", aliases = "not json"`,
	} {
		bad := flow.Bundle{flow.FileName: strings.Replace(datasetSrc, from, to, 1)}
		if probs := flow.Validate(bad, flow.Env{}); len(probs) == 0 {
			t.Errorf("%s: no problem reported", to)
		}
	}
}

func TestDatasetInfersFields(t *testing.T) {
	src := strings.Replace(datasetSrc, `fields = "slug:string, score:float", text = "slug"`, ``, 1)
	b := flow.Bundle{flow.FileName: src}
	written := map[string]string{}
	run(t, b, map[string]any{"posts": flow.Keyed([]map[string]any{{"slug": "a", "n": 2, "ok": true}}, "slug")}, func(c called) any {
		written[c.Args["path"].(string)] = c.Args["text"].(string)
		return map[string]any{}
	})
	cols, err := flow.ReadDatasetFiles(written)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range cols[0].Fields {
		got[f.Name] = f.Type
	}
	if got["slug"] != "string" || got["n"] != "int" || got["ok"] != "bool" {
		t.Errorf("inferred: %v", got)
	}
}

func TestDatasetIsChecked(t *testing.T) {
	cases := []struct {
		from, to, want string
	}{
		{`fields = "slug:string, score:float"`, `fields = "slug:uuid"`, `type "uuid" isn't one of`},
		{`collection = "techniques"`, `collection = "Bad Name"`, `isn't a collection name`},
		{`type = "notes.technique@1"`, `type = "noversion"`, `isn't a dataset type`},
		{`fields = "slug:string, score:float"`, `fields = "slug:float"`, `a key is a string or an int`},
	}
	for _, tc := range cases {
		src := strings.Replace(datasetSrc, tc.from, tc.to, 1)
		probs := flow.Validate(flow.Bundle{flow.FileName: src}, flow.Env{})
		if len(probs) != 1 || !strings.Contains(probs[0].Error(), tc.want) {
			t.Errorf("%s -> %s: problems %v, want %q", tc.from, tc.to, probs, tc.want)
		}
	}
	// An edited collection is written back.
	b, _, err := flow.Apply(flow.Bundle{flow.FileName: datasetSrc}, []flow.Op{{Op: "edit", ID: "save_ds", Set: map[string]json.RawMessage{"collection": json.RawMessage(`"skills"`)}}})
	if err != nil {
		t.Fatal(err)
	}
	script := b["steps/save_ds.star"]
	if !strings.Contains(script, `flow.dataset(id = "save_ds", over = "posts", collection = "skills"`) || !strings.Contains(script, `, order = 1)`) {
		t.Fatalf("round trip:\n%s", script)
	}
}

func TestReadDatasetFilesRefuses(t *testing.T) {
	schema := `{"type":"a.b@1","collection":"c","key":"id","fields":[{"name":"id","type":"string"}],"rows":1,"file":"datasets/c.jsonl"}`
	if _, err := flow.ReadDatasetFiles(map[string]string{"datasets/c.schema.json": schema}); err == nil || !strings.Contains(err.Error(), "not in the pack") {
		t.Errorf("missing rows: %v", err)
	}
	bad := strings.Replace(schema, `"string"`, `"uuid"`, 1)
	if _, err := flow.ReadDatasetFiles(map[string]string{"datasets/c.schema.json": bad, "datasets/c.jsonl": "{}\n"}); err == nil || !strings.Contains(err.Error(), `has type "uuid"`) {
		t.Errorf("bad type: %v", err)
	}
	if cols, err := flow.ReadDatasetFiles(map[string]string{"README.md": "x"}); err != nil || len(cols) != 0 {
		t.Errorf("no dataset: %v %v", cols, err)
	}
}

func TestDatasetSchemaFile(t *testing.T) {
	const schema = `{"type":"notes.technique@1","title":"Notes","collections":[{"name":"techniques","key":"info.slug","text":["info.label"],"embed":["info.label"],"history":{"mode":"all"},"fields":{"score":{"type":"int","path":"info.values[*]","reduce":"max","doc":"Peak","index":true}}}]}`
	source := strings.Replace(datasetSrc, `key = "slug", type = "notes.technique@1", fields = "slug:string, score:float", text = "slug"`, `schema_file = "schemas/notes.json"`, 1)
	b := flow.Bundle{flow.FileName: source, "schemas/notes.json": schema}
	if probs := flow.Validate(b, flow.Env{Served: func(string) bool { return true }}); len(probs) > 0 {
		t.Fatal(probs)
	}
	written := map[string]string{}
	run(t, b, map[string]any{"posts": []map[string]any{{"info": map[string]any{"slug": "one", "values": []int{1, 2}}}}}, func(c called) any {
		written[c.Args["path"].(string)] = c.Args["text"].(string)
		return map[string]any{}
	})
	cols, err := flow.ReadDatasetFiles(written)
	if err != nil {
		t.Fatal(err)
	}
	got, err := flow.DatasetTypeJSON(cols)
	if err != nil {
		t.Fatal(err)
	}
	var actual, want any
	json.Unmarshal(got, &actual)
	json.Unmarshal([]byte(schema), &want)
	if !reflect.DeepEqual(actual, want) {
		t.Fatalf("type changed: %s", got)
	}
	cols[0].Key = "other"
	if _, err := flow.DatasetTypeJSON(cols); err == nil {
		t.Fatal("mismatched collection accepted")
	}
}
