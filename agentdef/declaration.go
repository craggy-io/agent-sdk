package agentdef

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/craggy-io/script-services/schema"
	"github.com/craggy-io/script-services/starcompile"
	"go.starlark.net/starlark"
)

// workflowDeclaration evaluates only declarations. Calling runtime operations
// at file scope is rejected; run(input) is never called by the compiler.
// A workflow names no triggers: a host attaches them (craggy-harness's
// core.trigger@1).
func workflowDeclaration(ctx context.Context, u *starcompile.Unit) (*Workflow, error) {
	pre := starlark.StringDict{}
	for _, name := range workflowBuiltins {
		pre[name] = starlark.NewBuiltin(name, func(_ *starlark.Thread, b *starlark.Builtin, _ starlark.Tuple, _ []starlark.Tuple) (starlark.Value, error) {
			return nil, fmt.Errorf("%s is only available inside run(input)", b.Name())
		})
	}
	pre["schema"] = schema.Module()
	pre["role"] = RoleBuiltin()
	w := &Workflow{Name: u.Contribution().Ref.ID, Description: u.Contribution().Metadata.Description, Unit: u}
	pre["workflow"] = starlark.NewBuiltin("workflow", func(_ *starlark.Thread, _ *starlark.Builtin, args starlark.Tuple, kwargs []starlark.Tuple) (starlark.Value, error) {
		var desc string
		var input, agents, profiles, limits, roles starlark.Value
		if err := starlark.UnpackArgs("workflow", args, kwargs, "description?", &desc, "input?", &input, "agents?", &agents, "profiles?", &profiles, "limits?", &limits, "chat?", &w.Chat, "roles?", &roles); err != nil {
			return nil, err
		}
		var err error
		if w.Roles, err = ParseRoles(roles, w.Chat); err != nil {
			return nil, err
		}
		if input != nil {
			s, err := schema.Of(input)
			if err != nil {
				return nil, err
			}
			w.InputSchema, err = json.Marshal(s)
			if err != nil {
				return nil, err
			}
		}
		return starlark.None, nil
	})
	_, err := u.Exec(ctx, starcompile.ExecOptions{Predeclared: pre, ModulePredeclared: pre})
	return w, err
}
