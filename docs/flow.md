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

## Host built-ins

A host runs flow scripts with `flow.Builtins()` (`struct`, `json`,
`base64`, and `dedup`, the Go module `flow.dedup` runs on) plus its own
`call`. Lib needs every one of them.

`dedup.nearest(vectors, against, k = 1)` answers, for each vector, the `k`
of `against` closest by cosine, closest first, as `(index, cosine)` tuples.
Use it instead of a cosine written in Starlark: over embeddings of a
thousand or more dimensions that costs tens of thousands of steps a pair,
and a run of a few dozen items reaches the host's step limit.

## Reading only what is new: `since`

An input may name one of its where's parameters as `since`: the host binds
it, at each run, to when the same flow's most recent successful full run
started (the run whose pack a `previous:` input reads), as UTC RFC 3339 to
the second, the form craggy-data's `_first_seen` takes:

```yaml
meta:
  inputs:
    papers:
      dataset: arxiv/papers
      key: id
      where: "_first_seen > @since AND primary_subject = 'cs.LG'"
      since: {param: since, days: 30}
```

With no such run it is `days` days before now (30 when absent). So a flow
run on a schedule reads, and pays for, only the rows craggy-data first saw
since the last full run began; a sample binds the same value as a full run
would, and a failed run moves nothing on. `Input.BindSince(last, now)`
gives the parameters to send, for hosts; `Input.Check` refuses a bad name.

## Inputs from the previous pack

An input whose dataset is `previous:<collection>` reads the rows of
collection `<collection>` (`datasets/<collection>.jsonl`) from the pack of
the same flow's most recent successful **full** run, for the same owner:

```yaml
meta:
  inputs:
    works: {dataset: openalex/works, key: id}
    before: {dataset: "previous:works", key: id}
```

(`flow.input(dataset = "previous:works", key = "id")` in Starlark.) A first
run, or a previous pack without that collection, reads no rows, never an
error. A sample run reads the same previous full pack a full run would, so
they agree. Each row is keyed by `key` (`_key`) like any input. The host
pins what it read in the run's lineage: a pin with `dataset:
previous:<collection>`, `version` the pack's number and `digest` its
digest, or `digest: none` when there was none. `Input.Previous()` names
the collection; validation accepts the reference without asking
craggy-data about it. `ReadDatasetRows` reads a rows file through a
reader, bounded, for hosts that stream it.

`previous:<collection>@<n>` reads the collection from the flow's pack
`n` instead of its latest, so a run can start again from an earlier
pack (to redo what later runs removed, say). `Input.PreviousAt()` is that
number, 0 when the input names none and -1 when what follows the `@`
isn't a whole number from 1, which validation reports. A pack `n` that
doesn't exist, or wasn't made by a successful full run, is an error.

## Deduplicate

```python
flow.dedup(id, over, out = "", keys = "", text = "", vector = "", threshold = 0.9, prior = "", title = "")
```

Clusters the rows in `over` transitively (union-find) and outputs one row
per cluster into `out` (default: `over`):

- `keys`: comma-separated identity fields (dotted paths; a list value joins
  on each element). Two rows join when any field has an equal non-empty
  normalised value (`NormalizeKey`: trimmed, lower-cased; DOIs lose a
  `https://doi.org/`, `dx.doi.org` or `doi:` prefix; arXiv ids lose an
  `arxiv.org/abs/`, `/pdf/` or `arxiv:` prefix and a trailing `vN`). A
  value only matches the same field's.
- `text`: one field compared after `NormalizeText` (lower-cased,
  punctuation and white space collapsed to single spaces).
- `vector`: a field holding an embedding (`flow.embed`'s `embedding`);
  rows join when their cosine is at least `threshold`. Every new row is
  compared with every new row before it and every prior row:
  n(n-1)/2 + n·p pairs, at most `MaxDedupPairs` (12.5 million, about
  5,000 rows), past which the step fails. Keys and text are hashed, with
  no bound.
- `prior`: rows of an earlier run (typically an input read as
  `previous:<collection>` of this step's own output). A new row joining a
  prior row's cluster takes that row's `cluster` (prior rows sharing a
  `cluster` are one cluster) and gets `new: false`. Prior rows are not
  compared with each other by vector, and are never emitted.

Each output row is its cluster's first row (in `over` order) with:

- `cluster`: a matched prior's id; else `<field>:<normalised value>` of the
  first row's first non-empty keys value, else `text:` plus 16 hex digits
  of the SHA-256 of its normalised text, else `row:` plus those of its
  fields (except `_`-prefixed ones and the vector). An id another cluster
  or an unmatched prior row already holds gets `~2`, `~3`, ...
- `members`: the merged new rows' identities, not the rows (to keep rows
  small): each one's first non-empty keys value as written, else its
  `_key`, else `#<index in over>`.
- `new`: whether no prior row matched.
- `_keys`: the members' lineage keys, sorted.

Output order is the order of each cluster's first row, so the same rows
give the same output. Free: no model calls.
