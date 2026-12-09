# flow

A flow is a bundle of files published as the contribution kind
`core.flow@1`. Its `flow.yaml` is a canonical `graph.Node` document
(`github.com/craggy-io/graph-services/ir`), decoded and encoded strictly
through `graph-services/codec`, validated through `graph-services/validate`,
and structurally edited through `graph-services/edit`: `ports`, `sockets`,
`context`, `gates`, `limits`, `milestones`, and `body: {kind: graph, nodes, edges}`
with `forEach` (`over`, `where`, `key`), `when`, `else`, and `after`.

```yaml
kind: core.flow@1
title: Evidence review
archetype: craggy.flow@1
ports:
  in:
    - name: component
      type: text
  out:
    - name: summary
      type: text
requires: [core.packs.write@1]
body:
  kind: graph
  nodes:
    collect:
      node:
        kind: graph.node@1
        title: Collect evidence
        ports:
          in: [{name: component, type: text}]
          out: [{name: notes, type: json}, {name: component, type: text}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/collect.star}
    summarize:
      node:
        kind: graph.node@1
        title: Summarize evidence
        ports:
          in: [{name: evidence, type: json}, {name: where, type: text}]
          out: [{name: result, type: text}]
        body:
          kind: leaf
          carrier: {kind: script, ref: steps/summarize.star}
  edges:
    - from: self.in.component
      to: collect.in.component
    - from: collect.out.notes
      to: summarize.in.evidence
    - from: collect.out.component
      to: summarize.in.where
    - from: summarize.out.result
      to: self.out.summary
```

```python
# steps/summarize.star
def run(ctx):
    notes = ctx["inputs"]["evidence"]
    text = ctx["inputs"]["where"] + ": " + "; ".join(notes)
    call("core.packs.write@1", path = "summary.txt", text = text)
    return text
```

`flow` reads, edits, validates, and compiles script-only flows to Starlark
programs (`Bundle.Program`), while hosts execute general graphs on
`graph-services/runtime`.

```go
b, _ := flow.ReadDir(dir)
n, _ := b.Definition()                               // *ir.Node via graph-services/codec
h, _ := b.Header()                                   // summary Header
src, _ := b.Program()                                // Starlark program when ScriptsOnly(n)
b, summary, _ := flow.ApplyCommands(b, cmds)         // graph-services/edit commands
b, summary, _ = flow.Apply(b, ops)                   // bundle file, step, and graph ops
problems := flow.Validate(b, flow.Env{Host: "Host", Served: served, Forbid: []string{"studio."}})
```

## Canonical `core.flow@1` & Starlark Steps

- `ReadDefinition` decodes strict `core.flow@1` YAML/JSON via `graph-services/codec`
  and `RenderDefinition` encodes canonical YAML preserving `Body.Order`.
- `Order` topologically orders `body.nodes` across `body.edges`, `forEach.over`,
  and `after`, preserving authored `ChildOrder()` when unconstrained.
- `ScriptsOnly` reports flows whose children are all inline leaf scripts with no
  `when`, `gates`, `forEach`, or socket bindings; `Bundle.Program` compiles such
  flows into `flow.run_pipeline(ctx, PLAN, scripts)` over `@craggy/flow.star`.
- `@craggy/flow.star` (`Lib`) provides `flow.step`, `flow.run_pipeline`, and
  dataset/export/model helpers (`flow.dataset`, `flow.export`, `flow.decide`,
  `flow.ask`, `flow.agent`, `flow.call`, `flow.for_each`, etc.).
- Dataset helpers (`ReadDatasetFiles`, `DatasetTypeJSON`, `DatasetDir`,
  `CheckPath`, `DatasetCollection`) read and validate dataset pack files
  produced by `flow.dataset`.
