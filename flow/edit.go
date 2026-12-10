package flow

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/craggy-io/graph-services/codec"
	"github.com/craggy-io/graph-services/edit"
	"github.com/craggy-io/graph-services/ir"
	"github.com/craggy-io/graph-services/validate"
)

// Op is one edit to a flow bundle: a graph-services/edit Command, a bundle
// file write/delete, a flow title/input change, or an inner Starlark step edit.
type Op struct {
	Op      string                     `json:"op"`
	ID      string                     `json:"id,omitempty"`
	Command *edit.Command              `json:"command,omitempty"`
	NewNode *ir.ChildNode              `json:"newNode,omitempty"`
	Step    *Step                      `json:"step,omitempty"`
	After   string                     `json:"after,omitempty"`
	Parent  string                     `json:"parent,omitempty"`
	Set     map[string]json.RawMessage `json:"set,omitempty"`
	Path    string                     `json:"path,omitempty"`
	Text    *string                    `json:"text,omitempty"`
	Name    string                     `json:"name,omitempty"`
	Input   *Input                     `json:"input,omitempty"`
	Title   string                     `json:"title,omitempty"`
}

// ApplyCommands applies graph-services/edit Commands to the flow.yaml node in b,
// keeping step scripts in sync and re-encoding canonical flow.yaml.
func ApplyCommands(b Bundle, cmds []edit.Command, opts ...validate.Options) (Bundle, string, error) {
	if !b.IsDefinition() {
		return nil, "", fmt.Errorf("flow: the flow has no %s", DefinitionFile)
	}
	out := b.Clone()
	n, err := out.Definition()
	if err != nil {
		return nil, "", err
	}
	hadEmptyID := n.ID == ""
	if hadEmptyID {
		n.ID = "flow"
	}
	vopts := defaultValidateOpts(opts...)
	res, err := edit.Apply(n, cmds, vopts)
	if err != nil {
		return nil, "", err
	}
	if hadEmptyID {
		res.Node.ID = ""
	}
	syncBundleScripts(out, n, res.Node)
	res.Node.Requires = ScriptNeeds(out, res.Node)
	yml, err := RenderDefinition(res.Node)
	if err != nil {
		return nil, "", err
	}
	out[DefinitionFile] = yml
	if len(out) > MaxFiles {
		return nil, "", fmt.Errorf("a flow has at most %d files", MaxFiles)
	}
	return out, res.Summary, nil
}

func defaultValidateOpts(opts ...validate.Options) validate.Options {
	if len(opts) > 0 {
		if opts[0].Archetypes == nil {
			o := opts[0]
			o.Archetypes = codec.BuiltinArchetypes()
			return o
		}
		return opts[0]
	}
	return validate.Options{Archetypes: codec.BuiltinArchetypes()}
}

func syncBundleScripts(out Bundle, before, after *ir.Node) {
	beforeRefs := collectScriptRefs(before)
	afterRefs := collectScriptRefs(after)
	for ref, cid := range afterRefs {
		if _, exists := out[ref]; !exists && checkScriptPath(ref) == nil {
			title := cid
			if c, ok := after.Body.Nodes[cid]; ok && c.Inline != nil && c.Inline.Title != "" {
				title = c.Inline.Title
			}
			out[ref] = StepTemplate(cid, title, childInputNames(after, cid))
		}
	}
	for ref := range beforeRefs {
		if _, stillUsed := afterRefs[ref]; !stillUsed {
			delete(out, ref)
		}
	}
}

func collectScriptRefs(n *ir.Node) map[string]string {
	refs := map[string]string{}
	if n == nil {
		return refs
	}
	var walk func(node *ir.Node)
	walk = func(node *ir.Node) {
		if node == nil {
			return
		}
		for _, cid := range node.ChildOrder() {
			c := node.Body.Nodes[cid]
			if c.Inline == nil {
				continue
			}
			if c.Inline.Body.Kind == ir.BodyLeaf && c.Inline.Body.Carrier != nil && c.Inline.Body.Carrier.Kind == RunScript && c.Inline.Body.Carrier.Ref != "" {
				refs[c.Inline.Body.Carrier.Ref] = cid
			}
			if c.Inline.Body.Kind == ir.BodyGraph {
				walk(c.Inline)
			}
		}
	}
	walk(n)
	return refs
}

// Apply applies a sequence of Ops to a canonical flow bundle without mutating b.
func Apply(b Bundle, ops []Op) (Bundle, string, error) {
	if !b.IsDefinition() {
		return nil, "", fmt.Errorf("flow: the flow has no %s", DefinitionFile)
	}
	out := b.Clone()
	n, err := out.Definition()
	if err != nil {
		return nil, "", err
	}
	st := &editState{out: out, n: n}
	for i, op := range ops {
		if err := st.applyOne(op); err != nil {
			return nil, "", fmt.Errorf("op %d: %w", i, err)
		}
	}
	if st.scripts {
		before := len(st.n.Requires)
		st.n.Requires = ScriptNeeds(st.out, st.n)
		st.dirty = st.dirty || len(st.n.Requires) != before
	}
	if st.dirty {
		if err := validateNodeForEdit(st.n); err != nil {
			return nil, "", err
		}
		yml, err := RenderDefinition(st.n)
		if err != nil {
			return nil, "", err
		}
		st.out[DefinitionFile] = yml
	}
	if len(st.out) > MaxFiles {
		return nil, "", fmt.Errorf("a flow has at most %d files", MaxFiles)
	}
	return st.out, summarize(st.said), nil
}

type editState struct {
	out     Bundle
	n       *ir.Node
	dirty   bool
	scripts bool
	said    []string
}

func (st *editState) applyOne(op Op) error {
	if op.Command != nil {
		return st.applyGraphCmd(*op.Command)
	}
	if IsGraphOp(op.Op) {
		return st.applyGraphOp(op)
	}
	switch op.Op {
	case "add":
		return st.applyAdd(op)
	case "edit":
		return st.applyEdit(op)
	case "file":
		return st.applyFile(op)
	case "input":
		return st.applyInput(op)
	case "title":
		st.n.Title = op.Title
		st.dirty = true
		st.said = append(st.said, "renamed it")
		return nil
	default:
		return fmt.Errorf("unknown op %q", op.Op)
	}
}

// IsGraphOp reports whether kind names a structural graph-services/edit
// operation supported by Apply.
func IsGraphOp(kind string) bool {
	return isGraphOp(kind)
}

func isGraphOp(op string) bool {
	switch edit.OpKind(op) {
	case edit.OpWrap, edit.OpUnwrap, edit.OpInsert, edit.OpRemove, edit.OpRewire,
		edit.OpExposeSocket, edit.OpTightenSeal, edit.OpSetWhen, edit.OpAddGate,
		edit.OpSetLimits, edit.OpSetContext:
		return true
	}
	return false
}

func (st *editState) applyGraphCmd(cmd edit.Command) error {
	prev := st.n.Clone()
	hadEmptyID := st.n.ID == ""
	if hadEmptyID {
		st.n.ID = "flow"
	}
	res, err := edit.Apply(st.n, []edit.Command{cmd}, defaultValidateOpts())
	if err != nil {
		return err
	}
	if hadEmptyID {
		res.Node.ID = ""
	}
	st.n = res.Node
	syncBundleScripts(st.out, prev, st.n)
	st.dirty = true
	st.scripts = true
	st.said = append(st.said, res.Summary)
	return nil
}

func (st *editState) applyGraphOp(op Op) error {
	if op.Op == string(edit.OpRemove) {
		if _, exists := st.n.Body.Nodes[op.ID]; !exists {
			path, err := removeInLoop(st.out, st.n, op.ID)
			if err == nil {
				st.scripts = true
				st.said = append(st.said, "removed "+op.ID+" from "+path)
				return nil
			}
		}
		target := op.ID
		if target == "" {
			return fmt.Errorf("remove requires id")
		}
		return st.applyGraphCmd(edit.Command{Op: edit.OpRemove, Target: target})
	}
	if op.Op == string(edit.OpInsert) && op.NewNode != nil {
		id := op.ID
		if id == "" {
			id = op.NewNode.ID
		}
		return st.applyGraphCmd(edit.Command{Op: edit.OpInsert, NewNodeID: id, NewNode: op.NewNode})
	}
	return fmt.Errorf("graph op %q requires command", op.Op)
}

func (st *editState) applyAdd(op Op) error {
	if op.Parent != "" {
		if op.Step == nil {
			return fmt.Errorf("only a flow step goes inside a For each")
		}
		path, err := addInLoop(st.out, st.n, op)
		if err != nil {
			return err
		}
		st.scripts = true
		st.said = append(st.said, "added "+op.Step.ID()+" in "+path)
		return nil
	}
	if op.NewNode != nil {
		id := op.ID
		if id == "" {
			id = op.NewNode.ID
		}
		return st.applyGraphCmd(edit.Command{Op: edit.OpInsert, NewNodeID: id, NewNode: op.NewNode})
	}
	if op.Step != nil {
		id := op.Step.ID()
		if !stepIDPattern.MatchString(id) || id == "input" {
			return fmt.Errorf("a node id is a letter or _ then letters, digits, _ or -, and not \"input\"")
		}
		if op.Step.Kind == "code" {
			return fmt.Errorf("a Code step is a script node of its own: add a script node and write its script")
		}
		scriptRef := ScriptPath(id)
		child := ir.ChildNode{
			ID: id,
			Inline: &ir.Node{
				Kind:  ir.NodeKind.ID().String(),
				ID:    id,
				Title: op.Step.String("title"),
				Body: ir.Body{
					Kind:    ir.BodyLeaf,
					Carrier: &ir.Carrier{Kind: RunScript, Ref: scriptRef},
				},
			},
		}
		if child.Inline.Title == "" {
			child.Inline.Title = id
		}
		st.out[scriptRef] = stepScript(op.Step)
		return st.applyGraphCmd(edit.Command{Op: edit.OpInsert, NewNodeID: id, NewNode: &child})
	}
	return fmt.Errorf("add needs a command, newNode, or step")
}

func (st *editState) applyEdit(op Op) error {
	c, exists := st.n.Body.Nodes[op.ID]
	if !exists {
		path, err := editScriptStep(st.out, st.n, op.ID, op.Set)
		if err != nil {
			return err
		}
		st.scripts = true
		st.said = append(st.said, "changed "+op.ID+" in "+path)
		return nil
	}
	names, err := st.editChild(op.ID, &c, op.Set)
	if err != nil {
		return err
	}
	st.dirty = true
	st.scripts = true
	label := op.ID
	if c.Inline != nil && c.Inline.Title != "" {
		label = c.Inline.Title
	}
	st.said = append(st.said, "changed the "+strings.Join(sorted(names), ", ")+" of "+label)
	return nil
}

func (st *editState) editChild(cid string, c *ir.ChildNode, set map[string]json.RawMessage) ([]string, error) {
	var names []string
	args := map[string]json.RawMessage{}
	for name, raw := range set {
		names = append(names, name)
		switch name {
		case "id":
			// Handled after all other fields.
		case "title":
			var t string
			if err := json.Unmarshal(raw, &t); err != nil && string(raw) != "null" {
				return nil, fmt.Errorf("title is a string")
			}
			if c.Inline != nil {
				c.Inline.Title = t
			}
		case "after":
			var after []string
			if err := json.Unmarshal(raw, &after); err != nil {
				return nil, fmt.Errorf("after is a list of child ids")
			}
			c.After = after
		case "when":
			var w ir.When
			if err := json.Unmarshal(raw, &w); err != nil {
				return nil, fmt.Errorf("when: %w", err)
			}
			c.When = w
		case "else":
			var e ir.ElseAction
			if err := json.Unmarshal(raw, &e); err != nil {
				return nil, fmt.Errorf("else: %w", err)
			}
			c.Else = e
		case "gates":
			var gates []ir.Gate
			if err := json.Unmarshal(raw, &gates); err != nil {
				return nil, fmt.Errorf("gates: %w", err)
			}
			c.Gates = gates
		case "limits":
			var lim *ir.Limits
			if err := json.Unmarshal(raw, &lim); err != nil {
				return nil, fmt.Errorf("limits: %w", err)
			}
			c.Limits = lim
		case "forEach":
			var fe *ir.ForEach
			if err := json.Unmarshal(raw, &fe); err != nil {
				return nil, fmt.Errorf("forEach: %w", err)
			}
			c.ForEach = fe
		case "carrier":
			var car *ir.Carrier
			if err := json.Unmarshal(raw, &car); err != nil {
				return nil, fmt.Errorf("carrier: %w", err)
			}
			if c.Inline != nil {
				c.Inline.Body.Carrier = car
			}
		default:
			args[name] = raw
		}
	}
	st.n.Body.Nodes[cid] = *c
	if raw, ok := set["id"]; ok {
		var newID string
		if err := json.Unmarshal(raw, &newID); err != nil {
			return nil, fmt.Errorf("id is a string")
		}
		if newID != cid {
			if err := renameChild(st.n, cid, newID); err != nil {
				return nil, err
			}
			cid = newID
		}
	}
	if len(args) > 0 {
		car := ChildCarrier(st.n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			return nil, fmt.Errorf("child %s has no script to edit", cid)
		}
		fs, ok := ScriptStep(car.Ref, st.out[car.Ref])
		if !ok {
			return nil, fmt.Errorf("%s isn't one flow step, so %s are changed in the script itself", car.Ref, strings.Join(sorted(keys(args)), ", "))
		}
		if err := setArgs(fs, args); err != nil {
			return nil, err
		}
		text, err := SetScriptStep(car.Ref, st.out[car.Ref], fs)
		if err != nil {
			return nil, err
		}
		st.out[car.Ref] = text
	}
	return names, nil
}

func renameChild(n *ir.Node, oldID, newID string) error {
	if !stepIDPattern.MatchString(newID) || newID == "input" {
		return fmt.Errorf("a node id is a letter or _ then letters, digits, _ or -, and not \"input\"")
	}
	if _, exists := n.Body.Nodes[newID]; exists {
		return fmt.Errorf("a child %q already exists", newID)
	}
	c := n.Body.Nodes[oldID]
	c.ID = newID
	if c.Inline != nil && c.Inline.ID == oldID {
		c.Inline.ID = newID
	}
	delete(n.Body.Nodes, oldID)
	n.Body.Nodes[newID] = c
	for i, id := range n.Body.Order {
		if id == oldID {
			n.Body.Order[i] = newID
		}
	}
	for sid, sc := range n.Body.Nodes {
		for j, dep := range sc.After {
			if dep == oldID {
				sc.After[j] = newID
			}
		}
		if sc.ForEach != nil {
			if ep, ok := ir.ParseEndpoint(sc.ForEach.Over); ok && ep.Node == oldID {
				ep.Node = newID
				sc.ForEach.Over = ep.String()
			}
		}
		n.Body.Nodes[sid] = sc
	}
	for i, e := range n.Body.Edges {
		if ep, ok := ir.ParseEndpoint(e.From); ok && ep.Node == oldID {
			ep.Node = newID
			n.Body.Edges[i].From = ep.String()
		}
		if ep, ok := ir.ParseEndpoint(e.To); ok && ep.Node == oldID {
			ep.Node = newID
			n.Body.Edges[i].To = ep.String()
		}
	}
	for i, s := range n.Sockets {
		if cid, csock, ok := strings.Cut(s.ExposedFrom, "."); ok && cid == oldID {
			n.Sockets[i].ExposedFrom = newID + "." + csock
		}
	}
	return nil
}

func (st *editState) applyFile(op Op) error {
	if err := CheckPath(op.Path); err != nil {
		return err
	}
	switch {
	case op.Path == FileName:
		return fmt.Errorf("a flow is declared in %s, and its scripts do the work: it has no %s", DefinitionFile, op.Path)
	case op.Path == DefinitionFile:
		if op.Text == nil {
			return fmt.Errorf("%s can't be removed", DefinitionFile)
		}
		nd, err := ReadDefinition([]byte(*op.Text))
		if err != nil {
			return err
		}
		st.n = nd
		st.out[DefinitionFile] = *op.Text
		st.dirty = false
		st.said = append(st.said, "rewrote "+DefinitionFile)
		for _, cid := range nd.ChildOrder() {
			car := ChildCarrier(nd.Body.Nodes[cid])
			if car == nil || car.Kind != RunScript || car.Ref == "" {
				continue
			}
			if _, ok := st.out[car.Ref]; !ok && checkScriptPath(car.Ref) == nil {
				st.out[car.Ref] = StepTemplate(cid, nd.Body.Nodes[cid].Inline.Title, childInputNames(nd, cid))
				st.scripts = true
				st.said = append(st.said, "wrote "+car.Ref)
			}
		}
		return nil
	case op.Text == nil:
		delete(st.out, op.Path)
		st.said = append(st.said, "removed "+op.Path)
	default:
		if len(*op.Text) > MaxFileBytes {
			return fmt.Errorf("%s is too large", op.Path)
		}
		_, existed := st.out[op.Path]
		st.out[op.Path] = *op.Text
		if existed {
			st.said = append(st.said, "rewrote "+op.Path)
		} else {
			st.said = append(st.said, "wrote "+op.Path)
		}
	}
	if strings.HasSuffix(op.Path, ".star") {
		st.scripts = true
	}
	return nil
}

func (st *editState) applyInput(op Op) error {
	inputs := readMetaInputs(st.n.Meta)
	if inputs == nil {
		inputs = map[string]Input{}
	}
	if op.Input == nil {
		delete(inputs, op.Name)
		filtered := st.n.Ports.In[:0:0]
		for _, p := range st.n.Ports.In {
			if p.Name != op.Name {
				filtered = append(filtered, p)
			}
		}
		st.n.Ports.In = filtered
		st.said = append(st.said, "removed input "+op.Name)
	} else {
		if !nameRE.MatchString(op.Name) {
			return fmt.Errorf("an input's name is a letter or _ then letters, digits or _")
		}
		typ := op.Input.Type
		if !op.Input.IsValue() {
			typ = "dataset.rows"
		}
		port := ir.Port{Name: op.Name, Type: typ, Description: op.Input.Label}
		replaced := false
		for i, p := range st.n.Ports.In {
			if p.Name == op.Name {
				st.n.Ports.In[i] = port
				replaced = true
				break
			}
		}
		if !replaced {
			st.n.Ports.In = append(st.n.Ports.In, port)
		}
		inputs[op.Name] = *op.Input
		st.said = append(st.said, "set input "+op.Name)
	}
	writeMetaInputs(st.n, inputs)
	st.dirty = true
	return nil
}

func validateNodeForEdit(n *ir.Node) error {
	check := n
	if check.ID == "" {
		cp := n.Clone()
		cp.ID = "flow"
		check = cp
	}
	if diags := validate.Node(check, defaultValidateOpts()); len(diags) > 0 {
		msgs := make([]string, len(diags))
		for i, d := range diags {
			msgs[i] = d.String()
		}
		return fmt.Errorf("validation failed: %s", strings.Join(msgs, "; "))
	}
	return nil
}

// ScriptNeeds returns n.Requires with every capability named by child script nodes added.
func ScriptNeeds(b Bundle, n *ir.Node) []string {
	out := append([]string{}, n.Requires...)
	if n == nil {
		return out
	}
	for _, cid := range n.ChildOrder() {
		car := ChildCarrier(n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			continue
		}
		for _, c := range ScriptCalls(car.Ref, b[car.Ref]) {
			if !contains(out, c) {
				out = append(out, c)
			}
		}
	}
	return out
}

func stepScript(s *Step) string {
	var b strings.Builder
	title := s.String("title")
	if title == "" {
		title = s.ID()
	}
	b.WriteString(`"""` + strings.ReplaceAll(title, `"""`, `'''`) + `."""` + "\n\n")
	b.WriteString("load(" + quote(Module) + ", \"flow\")\n\ndef run(ctx):\n")
	b.WriteString("    return flow.step(ctx, " + renderStep(s, 1) + ")\n")
	return b.String()
}

func editScriptStep(b Bundle, n *ir.Node, id string, set map[string]json.RawMessage) (string, error) {
	for _, cid := range n.ChildOrder() {
		car := ChildCarrier(n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			continue
		}
		root, ok := ScriptStep(car.Ref, b[car.Ref])
		if !ok {
			continue
		}
		target := Find([]*Step{root}, id)
		if target == nil {
			continue
		}
		if err := setArgs(target, set); err != nil {
			return "", err
		}
		text, err := SetScriptStep(car.Ref, b[car.Ref], root)
		if err != nil {
			return "", err
		}
		b[car.Ref] = text
		return car.Ref, nil
	}
	return "", fmt.Errorf("no step %q", id)
}

func addInLoop(b Bundle, n *ir.Node, op Op) (string, error) {
	for _, cid := range n.ChildOrder() {
		car := ChildCarrier(n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			continue
		}
		root, ok := ScriptStep(car.Ref, b[car.Ref])
		if !ok {
			continue
		}
		loop := Find([]*Step{root}, op.Parent)
		if loop == nil {
			continue
		}
		if loop.Kind != "for_each" {
			return "", fmt.Errorf("%s isn't a For each", op.Parent)
		}
		if Find([]*Step{root}, op.Step.ID()) != nil {
			return "", fmt.Errorf("a step %q already exists", op.Step.ID())
		}
		inner := loop.Steps()
		at := 0
		if op.After != "" {
			at = -1
			for i, x := range inner {
				if x.ID() == op.After {
					at = i + 1
				}
			}
			if at < 0 {
				return "", fmt.Errorf("no step %q in %s to put it after", op.After, op.Parent)
			}
		}
		next := append([]*Step{}, inner[:at]...)
		next = append(next, op.Step)
		loop.Set("steps", append(next, inner[at:]...))
		text, err := SetScriptStep(car.Ref, b[car.Ref], root)
		if err != nil {
			return "", err
		}
		b[car.Ref] = text
		return car.Ref, nil
	}
	return "", fmt.Errorf("no For each %q", op.Parent)
}

func removeInLoop(b Bundle, n *ir.Node, id string) (string, error) {
	for _, cid := range n.ChildOrder() {
		car := ChildCarrier(n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			continue
		}
		root, ok := ScriptStep(car.Ref, b[car.Ref])
		if !ok || root.ID() == id || Find([]*Step{root}, id) == nil {
			continue
		}
		var drop func(steps []*Step) []*Step
		drop = func(steps []*Step) []*Step {
			out := steps[:0:0]
			for _, st := range steps {
				if st.ID() == id {
					continue
				}
				if inner := st.Steps(); inner != nil {
					st.Set("steps", drop(inner))
				}
				out = append(out, st)
			}
			return out
		}
		root.Set("steps", drop(root.Steps()))
		text, err := SetScriptStep(car.Ref, b[car.Ref], root)
		if err != nil {
			return "", err
		}
		b[car.Ref] = text
		return car.Ref, nil
	}
	return "", fmt.Errorf("no step %q", id)
}

func setArgs(s *Step, set map[string]json.RawMessage) error {
	for name, raw := range set {
		if name == "kind" || name == "steps" || name == "id" {
			return fmt.Errorf("%s can't be edited; write the script", name)
		}
		v, err := fromJSON(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if v == nil {
			s.Args = removeArg(s.Args, name)
		} else {
			s.Set(name, v)
		}
	}
	return nil
}

func summarize(said []string) string {
	if len(said) == 0 {
		return "no change"
	}
	s := strings.Join(said, ", ")
	if len(said) > 3 {
		s = strings.Join(said[:3], ", ") + fmt.Sprintf(" and %d more changes", len(said)-3)
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func removeArg(args []Arg, name string) []Arg {
	out := args[:0:0]
	for _, a := range args {
		if a.Name != name {
			out = append(out, a)
		}
	}
	return out
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sorted(s []string) []string {
	out := append([]string{}, s...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// FlowSteps returns each Starlark flow step run by script leaf children in b.
func (b Bundle) FlowSteps() []*Step {
	n, err := b.Definition()
	if err != nil {
		return nil
	}
	var out []*Step
	for _, cid := range n.ChildOrder() {
		car := ChildCarrier(n.Body.Nodes[cid])
		if car == nil || car.Kind != RunScript {
			continue
		}
		if fs, ok := ScriptStep(car.Ref, b[car.Ref]); ok {
			out = append(out, fs)
		}
	}
	return out
}

// Needs returns requires with every capability called by steps added in order.
func Needs(steps []*Step, requires []string) []string {
	out := append([]string{}, requires...)
	Walk(steps, func(s *Step, _ *Step) {
		if c := s.Calls(); c != "" && CheckRef(c) == nil && !contains(out, c) {
			out = append(out, c)
		}
	})
	return out
}
