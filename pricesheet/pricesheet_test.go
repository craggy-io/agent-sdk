package pricesheet

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/craggy-io/agent-sdk/config"
	"github.com/craggy-io/foundation-kit/eventlog"
	"github.com/google/jsonschema-go/jsonschema"
)

func testKey(t *testing.T, id string) (eventlog.Signer, eventlog.Key) {
	t.Helper()
	k, err := eventlog.GenerateKey(id)
	if err != nil {
		t.Fatal(err)
	}
	s, err := k.Signer()
	if err != nil {
		t.Fatal(err)
	}
	return s, k.Key()
}

func sheetV(v int64) Sheet {
	s := Builtin()
	s.Version = v
	s.Published = time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	return s
}

func TestBuiltin(t *testing.T) {
	s := Builtin()
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
	if s.Version != 0 {
		t.Fatalf("builtin version %d, want 0 so any published sheet wins", s.Version)
	}
	if s.Tier(Decision).ID == "" || s.Tier(Audio).ID != "x-ai/grok-voice-tts-1.0" || s.Tier(Audio).PriceUnit != "characters" {
		t.Fatalf("purpose-specific defaults: %+v %+v", s.Tier(Decision), s.Tier(Audio))
	}
}

func TestLegacySheetGetsNewDefaultsAfterVerification(t *testing.T) {
	signer, key := testKey(t, "legacy")
	legacy := sheetV(1)
	delete(legacy.Models, Decision)
	delete(legacy.Models, Audio)
	data, err := Sign(t.Context(), signer, legacy)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(data, []eventlog.Key{key})
	if err != nil {
		t.Fatal(err)
	}
	if got.Tier(Decision).ID != Builtin().Tier(Decision).ID || got.Tier(Audio).ID != Builtin().Tier(Audio).ID {
		t.Fatalf("legacy defaults: %+v", got.Models)
	}
}

func TestTrustedRoots(t *testing.T) {
	if keys := TrustedRoots(); len(keys) == 0 || keys[0].ID != "craggy-prices-1" {
		t.Fatalf("roots %+v", keys)
	}
}

func TestSignVerify(t *testing.T) {
	signer, key := testKey(t, "k1")
	data, err := Sign(context.Background(), signer, sheetV(3))
	if err != nil {
		t.Fatal(err)
	}
	got, err := Verify(data, []eventlog.Key{key})
	if err != nil {
		t.Fatal(err)
	}
	if got.Version != 3 || got.Tier(Med).ID == "" {
		t.Fatalf("got %+v", got)
	}

	_, other := testKey(t, "k1")
	if _, err := Verify(data, []eventlog.Key{other}); err == nil {
		t.Fatal("a sheet signed by another key with the same ID was trusted")
	}
	if _, err := Verify(data, nil); err == nil {
		t.Fatal("a sheet with no trusted roots was trusted")
	}
	tampered := bytes.Replace(data, []byte(`"version":3`), []byte(`"version":9`), 1)
	if _, err := Verify(tampered, []eventlog.Key{key}); err == nil {
		t.Fatal("a tampered sheet was trusted")
	}
}

func TestSignRefusesABadSheet(t *testing.T) {
	signer, _ := testKey(t, "k1")
	s := sheetV(1)
	s.Models = map[string]Model{Low: {ID: "x"}, "huge": {ID: "y"}}
	_, err := Sign(context.Background(), signer, s)
	if err == nil {
		t.Fatal("signed a sheet missing slots")
	}
	for _, want := range []string{"no model for med", "no model for embed", `unknown slot "huge"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not say %q", err, want)
		}
	}
}

func TestProfiles(t *testing.T) {
	s := sheetV(1)
	s.Models[High] = Model{ID: "anthropic/claude-opus-5.5", MaxOutput: 8000}
	c := config.Defaults()
	s.Profiles(&c)
	if c.Profiles["deep"].Model != "anthropic/claude-opus-5.5" || c.Profiles["deep"].MaxOutputTokens > 8000 {
		t.Fatalf("deep = %+v", c.Profiles["deep"])
	}
	if c.Profiles["deep"].Fallbacks != nil {
		t.Fatalf("deep has no fallback on this sheet, but got %v", c.Profiles["deep"].Fallbacks)
	}
	med := s.Tier(Med)
	if d := c.Profiles["default"]; d.Model != med.ID || len(d.Fallbacks) != 1 || d.Fallbacks[0] != med.Fallback.ID {
		t.Fatalf("default = %+v", d)
	}
	if c.Profiles["fast"].Model != s.Tier(Low).ID {
		t.Fatalf("fast = %+v", c.Profiles["fast"])
	}
}

type server struct {
	srv   *httptest.Server
	body  atomic.Value
	calls atomic.Int32
}

func serve(t *testing.T) *server {
	s := &server{}
	s.body.Store([]byte(nil))
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		s.calls.Add(1)
		b := s.body.Load().([]byte)
		if b == nil {
			http.NotFound(w, nil)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func TestReader(t *testing.T) {
	ctx := context.Background()
	signer, key := testKey(t, "k1")
	srv := serve(t)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	cache := filepath.Join(t.TempDir(), "sheet.json")
	r := &Reader{URL: srv.srv.URL, Roots: []eventlog.Key{key}, CacheFile: cache, Now: func() time.Time { return now }}

	// Nothing published: the built-in sheet, and the failure reported.
	if s := r.Current(ctx); s.Version != 0 || r.Status().Source != "built-in" || r.Status().Error == "" {
		t.Fatalf("got v%d %+v", s.Version, r.Status())
	}

	publish := func(v int64) {
		data, err := Sign(ctx, signer, sheetV(v))
		if err != nil {
			t.Fatal(err)
		}
		srv.body.Store(data)
	}
	publish(5)
	// Within MaxAge nothing is fetched.
	if s := r.Current(ctx); s.Version != 0 || srv.calls.Load() != 1 {
		t.Fatalf("fetched within MaxAge: v%d, %d calls", s.Version, srv.calls.Load())
	}
	now = now.Add(time.Hour)
	if s := r.Current(ctx); s.Version != 5 || r.Status().Source != "fetched" || r.Status().Error != "" {
		t.Fatalf("got v%d %+v", s.Version, r.Status())
	}

	// An older sheet is refused; the held one stays.
	publish(4)
	if s, st := r.Refresh(ctx); s.Version != 5 || !strings.Contains(st.Error, "older") {
		t.Fatalf("rolled back to v%d %+v", s.Version, st)
	}

	// A broken file is refused too.
	srv.body.Store([]byte(`{"signature":{},"sheet":{}}`))
	if s, st := r.Refresh(ctx); s.Version != 5 || st.Error == "" {
		t.Fatalf("got v%d %+v", s.Version, st)
	}

	// A new reader starts from the kept file, unreachable or not.
	srv.srv.Close()
	r2 := &Reader{URL: srv.srv.URL, Roots: []eventlog.Key{key}, CacheFile: cache, Now: func() time.Time { return now }}
	if s := r2.Current(ctx); s.Version != 5 || r2.Status().Source != "cache" {
		t.Fatalf("got v%d %+v", s.Version, r2.Status())
	}
}

func TestBuiltinFallbacks(t *testing.T) {
	s := Builtin()
	for _, slot := range []string{Low, Med, High, Decision} {
		m := s.Tier(slot)
		if m.Fallback == nil || m.Fallback.ID == m.ID || m.Fallback.InUSDPerM > m.InUSDPerM || m.Fallback.OutUSDPerM > m.OutUSDPerM {
			t.Errorf("%s: fallback %+v of %s should be another model at no higher a price", slot, m.Fallback, m.ID)
		}
	}
	if s.Tier(Embed).Fallback != nil {
		t.Error("embed has a fallback")
	}
}

func TestCheckFallbacks(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*Sheet)
		want string
	}{
		{"itself", func(s *Sheet) { m := s.Models[Low]; m.Fallback = &Fallback{ID: m.ID, InUSDPerM: 1}; s.Models[Low] = m }, "low's fallback is"},
		{"unpriced", func(s *Sheet) { m := s.Models[Low]; m.Fallback = &Fallback{ID: "x/free"}; s.Models[Low] = m }, "needs its prices"},
		{"negative", func(s *Sheet) {
			m := s.Models[Med]
			m.Fallback = &Fallback{ID: "x/y", InUSDPerM: -1, OutUSDPerM: 1}
			s.Models[Med] = m
		}, "needs its prices"},
		{"no id", func(s *Sheet) { m := s.Models[Med]; m.Fallback = &Fallback{InUSDPerM: 1}; s.Models[Med] = m }, "fallback has no model id"},
		{"embed", func(s *Sheet) {
			m := s.Models[Embed]
			m.Fallback = &Fallback{ID: "x/emb", InUSDPerM: 1}
			s.Models[Embed] = m
		}, "embed can't have a fallback"},
		{"speech", func(s *Sheet) {
			m := s.Models[Audio]
			m.Fallback = &Fallback{ID: "x/y", InUSDPerM: 1}
			s.Models[Audio] = m
		}, "a fallback is priced per token"},
		{"v1", func(s *Sheet) { s.Format = FormatV1 }, "can't carry"},
	} {
		s := sheetV(1)
		s.Models = maps.Clone(s.Models)
		c.edit(&s)
		if err := s.Check(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: Check() = %v, want %q", c.name, err, c.want)
		}
	}
}

func TestSlotOfAndPricedByEitherID(t *testing.T) {
	s := sheetV(1)
	s.Models = maps.Clone(s.Models)
	m := s.Models[High]
	m.ID, m.InUSDPerM = "anthropic/claude-opus-5.5", 4
	m.Fallback = &Fallback{ID: "openai/gpt-6.2-astra", InUSDPerM: 3, OutUSDPerM: 15}
	s.Models[High] = m
	if slot, ok := s.SlotOf("openai/gpt-6.2-astra"); !ok || slot != High {
		t.Fatalf("SlotOf(fallback) = %q %v", slot, ok)
	}
	if got, ok := s.Priced("openai/gpt-6.2-astra"); !ok || got.InUSDPerM != 3 || got.Fallback != nil {
		t.Fatalf("Priced(fallback) = %+v %v", got, ok)
	}
	if got, ok := s.Priced("anthropic/claude-opus-5.5"); !ok || got.InUSDPerM != 4 {
		t.Fatalf("Priced(main) = %+v %v", got, ok)
	}
	// A model that is one slot's own and another's fallback is priced as the
	// slot's own.
	if slot, _ := s.SlotOf(s.Tier(Low).ID); slot != Low {
		t.Fatalf("SlotOf(low's model) = %q", slot)
	}
	if _, ok := s.Priced("nobody/none"); ok {
		t.Fatal("priced an unknown model")
	}
}

func TestLegacyIsReadByV1Readers(t *testing.T) {
	signer, key := testKey(t, "k1")
	s := sheetV(7)
	legacy := s.Legacy()
	if legacy.Format != FormatV1 || legacy.Tier(Med).Fallback != nil || s.Tier(Med).Fallback == nil {
		t.Fatalf("Legacy changed the sheet or kept a fallback: %+v", legacy.Tier(Med))
	}
	data, err := Sign(t.Context(), signer, legacy)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("fallback")) {
		t.Fatal("a v1 file names a fallback, which readers before v2 refuse")
	}
	got, err := Verify(data, []eventlog.Key{key})
	if err != nil || got.Version != 7 || got.Format != FormatV1 {
		t.Fatalf("v1 file: %+v %v", got, err)
	}
	// The v2 file round-trips its fallbacks.
	data, err = Sign(t.Context(), signer, s)
	if err != nil {
		t.Fatal(err)
	}
	got, err = Verify(data, []eventlog.Key{key})
	if err != nil || got.Tier(Low).Fallback == nil || got.Tier(Low).Fallback.ID != s.Tier(Low).Fallback.ID {
		t.Fatalf("v2 file: %+v %v", got.Tier(Low), err)
	}
}

// Hosts serve a sheet in capability outputs, whose schemas are derived from
// its Go types: a fallback must not make the type recursive.
func TestSheetSchemaDerives(t *testing.T) {
	if _, err := jsonschema.For[Sheet](nil); err != nil {
		t.Fatal(err)
	}
}
