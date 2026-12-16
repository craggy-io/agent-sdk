package flow

import (
	"testing"
	"time"
)

// BindSince binds the named parameter to the last full run's start, or to
// Days (else 30) days back, leaving the input's own params alone.
func TestBindSince(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	last := time.Date(2026, 12, 15, 6, 30, 5, 123, time.FixedZone("x", 3600))
	in := Input{Dataset: "arxiv/papers", Key: "id", Where: "_first_seen > @since", Params: map[string]any{"k": "v"}, Since: &Since{Param: "since"}}
	if got := in.BindSince(last, now); got["since"] != "2026-12-15T05:30:05Z" || got["k"] != "v" {
		t.Errorf("after a full run: %v", got)
	}
	if got := in.BindSince(time.Time{}, now); got["since"] != "2026-11-16T12:00:00Z" {
		t.Errorf("first run: %v", got)
	}
	in.Since.Days = 2
	if got := in.BindSince(time.Time{}, now); got["since"] != "2026-12-14T12:00:00Z" {
		t.Errorf("first run, 2 days: %v", got)
	}
	if _, ok := in.Params["since"]; ok {
		t.Error("BindSince changed the input's own params")
	}
	if got := (Input{Params: map[string]any{"k": 1}}).BindSince(last, now); len(got) != 1 {
		t.Errorf("no since: %v", got)
	}
	for _, bad := range []Since{{Param: ""}, {Param: "a-b"}, {Param: "x", Days: -1}} {
		if err := (Input{Key: "id", Since: &bad}).Check(); err == nil {
			t.Errorf("Check passed %+v", bad)
		}
	}
	if err := (Input{Dataset: "previous:works", Key: "id", Since: &Since{Param: "s"}}).Check(); err == nil {
		t.Error("Check passed since on a previous input")
	}
	if err := in.Check(); err != nil {
		t.Error(err)
	}
}
