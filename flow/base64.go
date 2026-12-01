package flow

import (
	"encoding/base64"
	"fmt"
	"strings"

	sl "go.starlark.net/starlark"
	"go.starlark.net/starlarkstruct"
)

// Base64 is the base64 module a host gives a flow's script beside json,
// and workflows too, so a script can send bytes it composed where a
// capability takes them as base64 (artifacts.import's data):
//
//	base64.encode(text or bytes) -> string, standard base64 with padding
//	base64.decode(string) -> bytes, from standard base64, padded or not
var Base64 = &starlarkstruct.Module{Name: "base64", Members: sl.StringDict{
	"encode": sl.NewBuiltin("base64.encode", base64Encode),
	"decode": sl.NewBuiltin("base64.decode", base64Decode),
}}

func base64Encode(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var v sl.Value
	if err := sl.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &v); err != nil {
		return nil, err
	}
	var raw string
	switch v := v.(type) {
	case sl.String:
		raw = string(v)
	case sl.Bytes:
		raw = string(v)
	default:
		return nil, fmt.Errorf("%s: got %s, want string or bytes", b.Name(), v.Type())
	}
	return sl.String(base64.StdEncoding.EncodeToString([]byte(raw))), nil
}

func base64Decode(_ *sl.Thread, b *sl.Builtin, args sl.Tuple, kwargs []sl.Tuple) (sl.Value, error) {
	var s string
	if err := sl.UnpackPositionalArgs(b.Name(), args, kwargs, 1, &s); err != nil {
		return nil, err
	}
	raw, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(s, "="))
	if err != nil {
		return nil, fmt.Errorf("%s: not base64: %v", b.Name(), err)
	}
	return sl.Bytes(raw), nil
}
