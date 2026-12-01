package flow

import (
	"strings"
	"testing"

	sl "go.starlark.net/starlark"
)

// base64 encodes text and bytes alike, decodes padded and unpadded input
// to bytes, and refuses what isn't base64.
func TestBase64RoundTrips(t *testing.T) {
	src := `
a = base64.encode("one\ntwo")
b = base64.encode(b"one\ntwo")
back = base64.decode(a)
bare = base64.decode("aGk")
`
	g, err := sl.ExecFile(&sl.Thread{}, "t.star", src, sl.StringDict{"base64": Base64})
	if err != nil {
		t.Fatal(err)
	}
	if g["a"] != sl.String("b25lCnR3bw==") || g["b"] != g["a"] {
		t.Fatalf("encoded %v and %v", g["a"], g["b"])
	}
	if g["back"] != sl.Bytes("one\ntwo") || g["bare"] != sl.Bytes("hi") {
		t.Fatalf("decoded %v and %v", g["back"], g["bare"])
	}
	for _, bad := range []string{`base64.decode("not base64!")`, `base64.encode(1)`} {
		if _, err := sl.ExecFile(&sl.Thread{}, "t.star", bad, sl.StringDict{"base64": Base64}); err == nil {
			t.Errorf("%s ran", bad)
		} else if strings.Contains(bad, "decode") && !strings.Contains(err.Error(), "not base64") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
