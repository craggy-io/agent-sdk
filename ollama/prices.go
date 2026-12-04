package ollama

import (
	"strings"
	"time"
)

// Price is a model's price in US dollars per million tokens.
type Price struct {
	In, CachedIn, Out float64
	// OffPeak is the price outside 12:00 to 18:00 UTC on weekdays and all
	// weekend, where the model has one.
	OffPeak *Price
}

// prices is ollama.com/pricing, read 2026-12-04. Ollama gives no API for
// it, so a model not here is priced as unknown.
var prices = map[string]Price{
	"beam":                {In: 0.125, CachedIn: 0.015, Out: 0.40},
	"clef":                {In: 0.24},
	"deepseek-v4.1-flash": {In: 0.30, CachedIn: 0.006, Out: 1.20, OffPeak: &Price{In: 0.15, CachedIn: 0.003, Out: 0.60}},
	"deepseek-v4-pro":     {In: 1.32, CachedIn: 0.044, Out: 3.96, OffPeak: &Price{In: 0.66, CachedIn: 0.022, Out: 1.98}},
	"ergo":                {In: 1.10, CachedIn: 0.033, Out: 3.30},
	"gemma4":              {In: 0.14, CachedIn: 0.05, Out: 0.40},
	"glm-5.4":             {In: 1.40, CachedIn: 0.26, Out: 4.40},
	"glm-5.3":             {In: 1.40, CachedIn: 0.26, Out: 4.40},
	"glm-5.3-flash":       {In: 0.15, CachedIn: 0.03, Out: 0.50},
	"glm-5.2":             {In: 1.40, CachedIn: 0.26, Out: 4.40},
	"gpt-oss:120b":        {In: 0.15, CachedIn: 0.014, Out: 0.60},
	"gpt-oss:20b":         {In: 0.07, CachedIn: 0.035, Out: 0.30},
	"hy4":                 {In: 0.834, CachedIn: 0.042, Out: 2.501},
	"inkling-2-small":     {In: 0.30, CachedIn: 0.03, Out: 1.00},
	"kimi-k3.1-pro":       {In: 2.00, CachedIn: 0.20, Out: 10.00},
	"kimi-k3":             {In: 3.00, CachedIn: 0.30, Out: 15.00},
	"kimi-k2.7-code":      {In: 0.95, CachedIn: 0.19, Out: 4.00},
	"kimi-k2.6":           {In: 0.95, CachedIn: 0.16, Out: 4.00},
	"mimo-v2.6-flash":     {In: 0.14, CachedIn: 0.0028, Out: 0.28},
	"mimo-v2.6-pro":       {In: 0.435, CachedIn: 0.0036, Out: 0.87},
	"minimax-m3.1-flash":  {In: 0.15, CachedIn: 0.015, Out: 0.60},
	"minimax-m3":          {In: 0.60, CachedIn: 0.12, Out: 2.40},
	"mistral-large-4":     {In: 0.70, CachedIn: 0.07, Out: 2.10},
	"muse-spark-open":     {In: 1.25, CachedIn: 0.15, Out: 4.25},
	"nemotron-3-super":    {In: 0.015, CachedIn: 0.015, Out: 0.60},
	"nemotron-3-ultra":    {In: 0.10, CachedIn: 0.10, Out: 3.00},
}

// PriceOf is a model's price at a time: by its full name (gpt-oss:120b),
// else by the name without its tag (deepseek-v4-pro:0813 is
// deepseek-v4-pro).
func PriceOf(id string, at time.Time) (Price, bool) {
	id = Normalize(id)
	p, ok := prices[id]
	if !ok {
		if base, _, cut := strings.Cut(id, ":"); cut {
			p, ok = prices[base]
		}
	}
	if !ok {
		return Price{}, false
	}
	if p.OffPeak != nil && offPeak(at) {
		return *p.OffPeak, true
	}
	return p, true
}

func offPeak(at time.Time) bool {
	at = at.UTC()
	if at.Weekday() == time.Saturday || at.Weekday() == time.Sunday {
		return true
	}
	return at.Hour() < 12 || at.Hour() >= 18
}

// Cost is what a request cost at a time, in US dollars: prompt includes
// the cached tokens. False when the model's price isn't known.
func Cost(id string, at time.Time, prompt, cached, completion int) (float64, bool) {
	p, ok := PriceOf(id, at)
	if !ok {
		return 0, false
	}
	fresh := max(prompt-cached, 0)
	return (float64(fresh)*p.In + float64(cached)*p.CachedIn + float64(completion)*p.Out) / 1e6, true
}
