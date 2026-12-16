package pricesheet

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/craggy-io/agent-sdk/config"
)

// Format names this version of the sheet: models may carry a Fallback.
const Format = "craggy.prices@2"

// FormatV1 is the first version, without fallbacks. It is still read, and
// still published at URLV1 for readers built before Format (they refuse any
// field they don't know).
const FormatV1 = "craggy.prices@1"

// URL is where the sheet is published.
const URL = "https://prices.craggy.io/v2/sheet.json"

// URLV1 is where the same sheet is published as FormatV1 (Legacy).
const URLV1 = "https://prices.craggy.io/v1/sheet.json"

// The slots a sheet names a model for. Low, Med and High are general tiers;
// Decision and Audio are purpose-specific defaults. Embed is pinned because
// vectors from different models can't be compared.
const (
	Low      = "low"
	Med      = "med"
	High     = "high"
	Decision = "decision"
	Audio    = "audio"
	Embed    = "embed"
)

// Tiers are the swappable slots, cheapest first.
var Tiers = []string{Low, Med, High}

var slots = []string{Low, Med, High, Decision, Audio, Embed}

// Model is the model behind a slot, with its price per million billed units.
type Model struct {
	// ID is the provider's ID for it (OpenRouter's, e.g. anthropic/claude-sonnet-5.5).
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	InUSDPerM  float64 `json:"in_usd_per_m"`
	OutUSDPerM float64 `json:"out_usd_per_m"`
	// Context is the context window in tokens; MaxOutput the cap on one answer.
	Context   int  `json:"context,omitempty"`
	MaxOutput int  `json:"max_output,omitempty"`
	Pinned    bool `json:"pinned,omitempty"`
	// Empty means tokens; speech models may bill characters or seconds.
	PriceUnit string `json:"price_unit,omitempty"`
	// Fallback is the model asked in its place, and priced as itself, only
	// when this one is unavailable (model.Unavailable: down, no endpoints,
	// a 5xx), never on a bad request or a refusal. Only a token-priced
	// slot's model has one; embed never does, since its vectors would not
	// compare.
	Fallback *Fallback `json:"fallback,omitempty"`
}

// Fallback is the model a slot's model falls back to: priced per token, with
// no fallback of its own. It is its own type, not a Model, so a sheet's
// schema is not recursive.
type Fallback struct {
	ID         string  `json:"id"`
	Title      string  `json:"title"`
	InUSDPerM  float64 `json:"in_usd_per_m"`
	OutUSDPerM float64 `json:"out_usd_per_m"`
	Context    int     `json:"context,omitempty"`
	MaxOutput  int     `json:"max_output,omitempty"`
}

// Model is the fallback as a Model, to price or describe it as one.
func (f Fallback) Model() Model {
	return Model{ID: f.ID, Title: f.Title, InUSDPerM: f.InUSDPerM, OutUSDPerM: f.OutUSDPerM, Context: f.Context, MaxOutput: f.MaxOutput}
}

// Models are the model and, when it has one, its fallback, in that order.
func (m Model) Models() []Model {
	if m.Fallback == nil {
		return []Model{m}
	}
	own := m
	own.Fallback = nil
	return []Model{own, m.Fallback.Model()}
}

// FallbackIDs are the provider IDs to put in a request's Fallbacks: the
// fallback's, or none.
func (m Model) FallbackIDs() []string {
	if m.Fallback == nil {
		return nil
	}
	return []string{m.Fallback.ID}
}

// InUSDPerToken is the input price of one token.
func (m Model) InUSDPerToken() float64 {
	if m.PriceUnit != "" {
		return 0
	}
	return m.InUSDPerM / 1e6
}

// OutUSDPerToken is the output price of one token.
func (m Model) OutUSDPerToken() float64 {
	if m.PriceUnit != "" {
		return 0
	}
	return m.OutUSDPerM / 1e6
}

// Cost is what one unit of a resource costs, e.g. gcp.run.vcpu_second.
type Cost struct {
	USD  float64 `json:"usd"`
	Unit string  `json:"unit"`
	// Source is where the price came from: "openrouter", "gcp" or "manual".
	Source string    `json:"source"`
	AsOf   time.Time `json:"as_of"`
}

// Sheet is one published price sheet.
type Sheet struct {
	Format string `json:"format"`
	// Version goes up by one with every publish; Builtin is 0.
	Version   int64            `json:"version"`
	Published time.Time        `json:"published"`
	Models    map[string]Model `json:"models"`
	Costs     map[string]Cost  `json:"costs"`
}

// Tier returns the model behind a slot. Older signed sheets predate the
// purpose-specific slots, so those use the built-in choice until republished.
func (s Sheet) Tier(slot string) Model {
	if m, ok := s.Models[slot]; ok {
		return m
	}
	if slot == Decision || slot == Audio {
		return Builtin().Models[slot]
	}
	return Model{}
}

// Cost returns a resource's cost.
func (s Sheet) Cost(key string) (Cost, bool) {
	c, ok := s.Costs[key]
	return c, ok
}

// SlotOf returns the slot whose model, or whose fallback, has this provider
// ID, preferring a slot's own model, then the cheapest tier, when several
// share it.
func (s Sheet) SlotOf(id string) (string, bool) {
	for _, slot := range slots {
		if s.Models[slot].ID == id {
			return slot, true
		}
	}
	for _, slot := range slots {
		if fb := s.Models[slot].Fallback; fb != nil && fb.ID == id {
			return slot, true
		}
	}
	return "", false
}

// Priced returns the model with this provider ID and its prices: a slot's
// model or a slot's fallback, in SlotOf's order. Price a call at the model
// that answered it.
func (s Sheet) Priced(id string) (Model, bool) {
	slot, ok := s.SlotOf(id)
	if !ok {
		return Model{}, false
	}
	m := s.Tier(slot)
	if m.ID != id {
		m = m.Fallback.Model()
	}
	return m, true
}

// Profiles points agent-sdk's profiles at the tiers: fast is Low, default is
// Med, deep is High, each with the tier's fallback as its only Fallbacks (or
// none), since the operator chose both. Ask with a provider wrapped in
// model.WithFallback, so the fallback is used only when the model is
// unavailable. The output cap is the lower of the two models'; everything
// else in the profile is kept.
func (s Sheet) Profiles(c *config.SessionConfig) {
	if c.Profiles == nil {
		c.Profiles = map[string]config.Profile{}
	}
	for name, slot := range map[string]string{"fast": Low, "default": Med, "deep": High} {
		m := s.Models[slot]
		p := c.Profiles[name]
		p.Model, p.Fallbacks = m.ID, m.FallbackIDs()
		for _, mm := range m.Models() {
			if mm.MaxOutput > 0 && (p.MaxOutputTokens == 0 || p.MaxOutputTokens > mm.MaxOutput) {
				p.MaxOutputTokens = mm.MaxOutput
			}
		}
		c.Profiles[name] = p
	}
}

// Legacy is the sheet as FormatV1, for URLV1: the same models without their
// fallbacks.
func (s Sheet) Legacy() Sheet {
	out := s
	out.Format = FormatV1
	out.Models = make(map[string]Model, len(s.Models))
	for slot, m := range s.Models {
		m.Fallback = nil
		out.Models[slot] = m
	}
	return out
}

// Check reports every problem with the sheet, or nil.
func (s Sheet) Check() error {
	var problems []string
	add := func(f string, a ...any) { problems = append(problems, fmt.Sprintf(f, a...)) }
	if s.Format != Format && s.Format != FormatV1 {
		add("format is %q, want %q", s.Format, Format)
	}
	if s.Version < 0 {
		add("version is negative")
	}
	// Decision and Audio are optional in legacy signed sheets. A reader
	// supplies their built-in defaults after verifying the old signature.
	for _, slot := range []string{Low, Med, High, Embed} {
		m, ok := s.Models[slot]
		switch {
		case !ok:
			add("no model for %s", slot)
		case m.ID == "":
			add("%s has no model id", slot)
		case m.InUSDPerM < 0 || m.OutUSDPerM < 0:
			add("%s has a negative price", slot)
		case slot == Embed && !m.Pinned:
			add("embed must be pinned")
		}
	}
	for _, slot := range []string{Decision, Audio} {
		if m, ok := s.Models[slot]; ok && (m.ID == "" || m.InUSDPerM < 0 || m.OutUSDPerM < 0) {
			add("%s needs a model id and non-negative prices", slot)
		}
	}
	for _, name := range sortedKeys(s.Models) {
		if !contains(slots, name) {
			add("unknown slot %q", name)
		}
		m := s.Models[name]
		if unit := m.PriceUnit; unit != "" && unit != "characters" && unit != "seconds" && unit != "provider" {
			add("%s has unknown price unit %q", name, unit)
		}
		fb := m.Fallback
		switch {
		case fb == nil:
		case s.Format == FormatV1:
			add("%s has a fallback, which %s can't carry", name, FormatV1)
		case name == Embed:
			add("embed can't have a fallback: vectors from another model can't be compared")
		case fb.ID == "":
			add("%s's fallback has no model id", name)
		case fb.ID == m.ID:
			add("%s's fallback is %s itself", name, m.ID)
		case fb.InUSDPerM < 0 || fb.OutUSDPerM < 0 || fb.InUSDPerM == 0 && fb.OutUSDPerM == 0:
			add("%s's fallback %s needs its prices", name, fb.ID)
		case m.PriceUnit != "":
			add("%s is priced per %s, and a fallback is priced per token", name, m.PriceUnit)
		}
	}
	for _, key := range sortedKeys(s.Costs) {
		c := s.Costs[key]
		if c.USD < 0 || c.Unit == "" || c.Source == "" {
			add("cost %s needs a non-negative usd, a unit and a source", key)
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New("pricesheet: " + strings.Join(problems, "; "))
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
