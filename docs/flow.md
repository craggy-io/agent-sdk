# flow

A flow is a bundle of files published as the contribution kind
`core.flow@1`. Its `flow.yaml` is a control document, written in the
control language's common form (craggy-harness
`docs/common-form-adr.md`), that declares the flow: its kind, its title,
its inputs and outputs, the capabilities it requires, its limits, and its
steps, with their order, how each step's output feeds later steps, each
step's carrier (a Starlark script, a capability, an agent's goal, a
workflow, another flow or a station), what a step repeats over, and the
gates its work waits at. A pipeline is the plainest flow: steps that
are scripts, run once each, in order. Craggy Studio edits flows and runs
the ones whose steps are all scripts in the cloud; the harness runs every
flow in its core, a work item per step and per thing a step repeats over,
and edits them with `core.flows.*`.

The formats flows replaced, `pipeline.yaml`, a whole-program
`pipeline.star` and a `flow.yaml` written before the common form, are read
in one place only: `Upgrade` (below).

```yaml
kind: core.flow@1
title: Evidence review
inputs:
  component: {type: text, label: Component, default: HTTP parser}
requires: [core.packs.write@1]
steps:
  - id: collect
    title: Collect evidence
    carrier: {script: steps/collect.star}
    inputs:
      component: input.component
  - id: summarize
    title: Summarize evidence
    carrier: {script: steps/summarize.star}
    inputs:
      evidence: collect          # the collect step's whole output
```

```python
# steps/summarize.star
def run(ctx):
    notes = ctx["inputs"]["evidence"]["notes"]
    text = "; ".join(notes)
    call("core.packs.write@1", path = "summary.txt", text = text)
    return text                  # this step's output
```

`flow` reads, edits, checks, translates and describes pipelines. It runs
nothing: a host runs the program `Bundle.Program` makes and gives it the
built-ins the library needs.

```go
b, _ := flow.ReadDir(dir)                 // or a Bundle from a store
d, _ := b.Definition()                    // d.Steps, d.Inputs, d.Requires
h, _ := b.Header()                        // title, inputs, requires
src, _ := b.Program()                     // what the host runs as pipeline.star
b, summary, _ := flow.Apply(b, ops)       // add, edit, move, remove, file, input, title
problems := flow.Validate(b, flow.Env{Host: "Craggy Studio", Served: served, Forbid: []string{"studio."}})
t := flow.Translate(legacy)               // pipeline.star to pipeline.yaml and a script per step
```

## The definition

- `flow.yaml` takes `kind`, `title`, `description`, `version`, `takes`,
  `inputs`, `outputs`, `requires`, `limits` and `steps`, and nothing else:
  a misspelt field is an error, never dropped. `kind` is `core.flow@1`
  and comes first; a flow.yaml without it is refused.
  `ReadDefinition` reads it; `Definition.Render` writes it canonically,
  inputs and step inputs in the order they were declared.
- An input is a dataset's rows (`{dataset, key, where, recipe, params,
  limit}`) or one value the run is given (`{type, label, default}`, a type
  from `ValueTypes`).
- A step is `{id, title, carrier, inputs, with, after}`. Its `carrier`
  (`StepDef.Carrier`) is exactly one of `script`, `capability`, `agent`
  (with its `goal`; `goal` alone is the host's default agent, and an agent
  takes `guidance` and the `output` schema its answer ends with),
  `workflow`, `flow` (`<bundle>/<id>`, pinned when a run starts, or
  `@<digest>`) and `station`. A carrier's field written beside the step's
  other fields, as flows were before the common form, is refused with what
  to write instead. `inputs` names what its work reads
  (a script's `ctx["inputs"]`, a capability's arguments, an agent's
  brief), each with a source: `input.<name>` for a flow input, `<step>`
  for a step's whole output, `<step>.<field>...` for a field of it, and
  `item` or `item.<field>` in a step that repeats. `with` are fixed values
  beside them. `after` lists steps it runs after without taking their
  output.
- `forEach` makes a step a work item per thing: each element of a list
  (`input.<name>`, `<step>`, `<step>.<field>`), or, over a step that itself
  repeats, each of that step's items once it is done, under the same key;
  `key` is the field that names an element's item. So an approval of one
  item lets only that item's later work go on.
- `when` and `else` (wait, skip, fail, ask) are the control language's
  transition for whether an item runs at all; `gates` are
  `{at: before-start|before-done, when, else, retries, expires}`, and a
  gate whose `when` names `decision` waits for a person (`StepDef.Asks`).
  On a step that repeats over a list, a gate `before-start` is asked of
  each work item: a person lets each one start, or sets it aside, and the
  rest go on. The host checks the transitions; `flow` checks their shape.
- A flow can also work over what a lab holds, as a campaign runs it:
  a `station` carrier runs a step at a station (a reusable gated step,
  `<station>` of the flow's bundle, `<bundle>/<station>`, or `lab/<name>`
  of the lab's own, pinned with `@<revision>`, given `with` and, over it,
  what its `inputs` name for the work item, a field that names nothing
  left out); `follows`
  names the step whose work in the lab a step runs on, once it is done
  (what a station step is brought; `after` only waits); `accepts`
  are the types the lab must hold for a step to be ready; `forEach`
  written as a mapping `{from: <step>, type: <type>}` or `{from: <step>,
  rows: <table type>, where, key}` repeats over the artifacts, or the
  rows of the tables, that step made, a work item each, `item` being the
  artifact or row; `requires` are capabilities a step needs installed;
  `show` is what its figure counts. A flow's `takes` are the types of
  what a run starts on, and `version` its author's revision count.
- `limits` are `{usd, minutes, calls}` for a whole run and `{usd,
  minutes}` for one item's; `emits` names the types a step leaves in the
  lab; `outputs` are what a run answers with, which a flow that calls it
  takes as that step's output.
- `Definition.Order` is the run's order: each step after what it takes and
  what it names in `after`, otherwise in the order listed. A step that
  needs one that doesn't exist, or steps that need each other in a cycle,
  are errors.
- The control language's words mean the same thing here: `id`, `title`,
  `after`, `forEach`, `when`, `else`, `gates`, `limits`, `emits`.

## A step's script

- A script defines `run(ctx)`. `ctx["inputs"]` holds what its step takes,
  `ctx["files"]` the bundle's files (not `testdata/`), `ctx["mode"]` the
  run's mode and `ctx["step"]` its id; the Craggy Harness adds
  `ctx["lab"]`, the lab it runs in. What `run` returns is the step's
  output, which later steps take by the step's id. It calls capabilities
  with `call(ref, **args)` over what the pipeline requires. In a lab that
  enables Lab Scripts it also has the `lab` module a Lab Script has
  (`lab.read`, `lab.emit_text` and the rest), its reads and emits kept as
  a run of their own with their lineage.
- A script may do its work with one flow step of the library:
  `return flow.step(ctx, flow.<kind>(...))` runs that step over what its
  step takes, the variables it reads being the names in `inputs`. A For
  each returns a dict of the lists it gathers, by name. `ScriptStep`
  reads such a script's flow step and `SetScriptStep` writes one back,
  keeping the rest of the script byte for byte; an editor shows its
  arguments as a form. Any other script is Starlark its author changes.
- `ScriptCalls` are the capabilities a script names: each
  `call("<ref>", ...)` with a constant ref and what its flow steps call.

## The program a host runs

A host that runs a flow a step at a time (the harness) runs each script
step's script with `run` as its entry. For a flow whose steps are all
scripts run once (`Definition.ScriptsOnly`), `Bundle.Program` makes, from
`flow.yaml`, the Starlark a host can run as one program, as
`pipeline.star`: it loads each step's script and calls
`flow.run_pipeline(ctx, PLAN, scripts)` with the steps in `Order`. The
runner gives each script what its step takes, keeps each output for the
steps after, prints a `flow:` line as each step starts and is done, and
returns how many items each step made. The program is never stored or
edited: change the definition or a script.

## Edits

`Apply` takes ops and returns the bundle changed, and a summary. An op
changes `pipeline.yaml` or one file: reordering or rewiring steps changes
the definition alone, and changing how a step works changes its script
alone.

- `add` with `def` adds a step and, when its script doesn't exist yet,
  writes one from `StepTemplate`. `add` with `step` (a flow step as JSON)
  adds a step whose script runs that flow step, wired to the steps that
  make the variables it reads and to the inputs it reads; with `parent`
  it goes inside the For each a step's script runs.
- `edit` sets a step's `id` (every step that takes it or runs after it
  follows), `title`, `script` (moved to the new path), `inputs` or
  `after`. Any other field is an argument of the flow step its script
  runs; an `edit` naming a flow step inside a script's For each changes
  that one, and `remove` takes one out.
- `move` puts a step after another in the list; `remove` takes it out,
  with its script unless another step runs it.
- `file` writes or removes a file. Writing `pipeline.yaml` is source
  editing: it must read as a definition, and it is kept as written.
- `input` and `title` change the header.
- After an op, what the scripts call joins `requires`; nothing is removed.

## Upgrading pipelines

`Upgrade` is the one place the replaced formats are read. A `flow.yaml`
written before the common form has its kind put first and each step's
carrier moved under `carrier`. A bundle with `pipeline.yaml` has it read
so and renamed `flow.yaml` (every field it has means the same). A whole-program `pipeline.star` is translated (below) when that can
be done faithfully, and otherwise kept byte for byte as `steps/program.star`,
the script of the flow's one step `program`, which takes every input and
whose output is the flow's `result`: it runs as it was written. A bundle
that is a flow already comes back unchanged, so upgrading twice is safe.
`IsLegacy` says whether a bundle needs it; `Apply` upgrades a legacy
bundle before its first edit.

### Translation

A legacy `pipeline.star`: a
`pipeline()` header, a `STEPS` list of flow steps and `run(ctx)` calling
`flow.run(ctx, STEPS)`. `Program` returns it as it was written, so a pinned
version, a published release and a run that resumes replay the program they
began with. `ReadHeader`, `ReadFlow` and `Flow.Source` still read it.

`Translate` turns one into a definition: a step per top-level flow step,
each script running that flow step through `flow.step`, each step taking
the variables it read from the step that last made them, a For each's
gathered variables as `<loop>.<name>`. A Code step's function moves, with
the rest of what `pipeline.star` defined, to `lib/code.star`, and its step
takes every variable before it, as the function was handed them. The
translation makes the same calls and prints the same progress as the
original: the package's tests run every pipeline they run both ways.

It refuses, and returns the original unchanged with the reason, a
pipeline it can't translate faithfully: a hand-written `run()` with no
`STEPS`, a `run()` that does more than `flow.run(ctx, STEPS)`, `STEPS`
used anywhere else, a Code step whose function changes the variables
it is handed, a step id a definition can't hold, or a step that reads an
input and a variable of the same name. `Upgrade` keeps such a pipeline
whole as one script step.

## Flow steps

- A flow step is a constant `flow.<kind>(...)` call with keyword
  arguments, so it reads back and writes out canonically. A Code step
  (`fn = name`) calls a function its script defines or loads.
- `Kinds` are the step kinds with their parameters, in `flow.star`'s
  order: read, for_each, agent, workflow, ask, decide, embed, keep_if,
  group, sort, save, export, dataset, call, code. `Step.Calls` is the capability a step calls, `Step.Reads`
  the variables it reads, and `Step.Line` where it is written. A `choice`
  parameter is one of its `Options`.
- `decide` asks `core.models.decide@1` one checked decision about its
  `input` (see [decide](decide.md)): `decision` is one of `Decisions` (bool,
  choice, choices, score, rank), `options` are comma-separated, `min` and
  `max` bound a score, `question` is a template. Its output is
  `{value, confidence, reason}`, the reason only with `explain`.
- `export` writes a list of items into the pack as one data file through
  `core.packs.write@1`, in one of `Formats`: `json` (an array), `jsonl`,
  `csv` (a header row, RFC 4180 quoting), `xml` (`<rows><row>`, a field
  whose name isn't an XML name as `<field name="...">`) or `yaml`. Its
  fields are those `fields` names, comma-separated, else every field the
  items have in the order they first appear, leaving out those starting
  with `_`. A nested value is written as JSON in its cell. Every item's
  input key is a source of the file.
- `dataset` saves a list of items as one collection of a dataset the run
  produces: whole rows keyed by its `key` field, written through
  `core.packs.write@1` as `datasets/<collection>.jsonl` with a
  `datasets/<collection>.schema.json` declaring the collection (its
  `type` — one per dataset, shared by every dataset step — key, fields
  and text fields). The declared fields are projections over the rows:
  undeclared fields (nested ones included) ride along whole, as the
  engine that holds dataset rows keeps them. `fields` names each field
  and type (`"slug:string, score:float"`, one of `FieldTypes`; a third
  part, `"pack:string:index"`, indexes the field); left empty, the
  fields and types are read from the items. `type_title` titles the
  dataset type (so a host generating it never borrows the pack's
  title), `aliases` names cross-source link keys as a JSON object
  (`{"cwe": {"path": "cwe", "pattern": "CWE-[0-9]+"}}`), and each
  collection's declaration records its order among the dataset's
  collections, in step order. A row with no key, two rows
  sharing one, or a value of the wrong kind fails the step. A host
  reads a pack's dataset back with `ReadDatasetFiles`.
- `call` calls any capability the host serves: `args` are fixed
  arguments and `bind` maps argument names to variables of earlier steps
  (`{"id": "post.url"}`). A host's step menu offers every capability this
  way, beside the named kinds.
- Inputs are `flow.input(dataset, key = ...)`, a craggy-data dataset's
  rows, or `flow.param(type, label = ..., default = ...)`, one value the
  run is given (`ValueTypes`: text, number, bool, lab, artifact,
  artifacts, json). A read step returns either.
- `agent` runs an agent made for the step, or with `agent = "<id>"` an
  installed agent with its own tools (`studio.agent` gets `agent` in its
  input). `workflow` runs an installed workflow on an earlier step's
  output.
- Steps travel as JSON: `{"kind": ..., <args in order>}`, a Code step's
  function as `{"$ref": name}`; an argument equal to its default is left out.

## Hosts

A host runs `Bundle.Program` as `pipeline.star` and gives the run:

- the built-ins `call(ref, **args)` (over the capabilities the pipeline
  requires), `struct`, `json`, `base64` (`Base64`: `encode(text or bytes)`
  to a string, `decode(string)` to bytes, so a script can send a file it
  composed to `artifacts.import` as `name` and `data`) and a `pipeline`
  that does nothing;
- `Bundle.Modules()` to load (`Lib` as `@craggy/flow.star`, and the
  bundle's own `.star` files, each step's script among them);
- `ctx = {"inputs": {...}, "files": Bundle.Flow(), "mode": ...}`, with the
  inputs read once before the run, each row marked by `Keyed`, and the
  value inputs from `Values` (what the run was given, else defaults).
  `TestInputs` reads a test run's datasets from `testdata/inputs.json`;
  `Input.Check` refuses a key or filter a query mustn't take.

It reads progress from the run's `print()` lines with `ReadEvent`: a step
starting (with the item and its input keys inside a For each) or done with
the count it made. For nested For each steps, `items` gives the item index
at each depth from outermost to innermost; `item` remains the immediate index.
Nested outputs are gathered into a flat list after each loop, and output
lineage includes the keys from all enclosing items.

`CallKey` is a call's content address (capability and canonical input):
what a host keys a run's answers by, as Studio's step cache and the
harness's run journal do.

`Env` holds what only the host knows: its name for messages, what it
serves, its models and their output caps, its datasets, namespaces a
pipeline may never name (`Forbid`), whether it gives value inputs
(`Values`), its installed agents, workflows, capabilities and flows
(`Agent`, `Workflow`, `Capability`, `Flow`), and the step kinds it runs
(`Runs`: Craggy Studio runs scripts). A host without them refuses steps
that need them.


A Save as dataset step can use a complete content schema from the pipeline bundle.
For example, `flow.dataset(id="save", over="rows", collection="notes", schema_file="schemas/notes.json")`
takes the key, projections, aliases and type from that file. Use one step for
each collection. The host carries the complete type into the pack, preserving
projection paths, history, embedding and collection order.
