# pricesheet

The Craggy price sheet: which model sits behind each tier, and what models
and cloud resources cost. Services ask for a tier, never a model ID; the
operator picks the model behind each tier in craggy-manager, and a job
publishes the choice with current prices as one signed file at
`https://prices.craggy.io/v2/sheet.json` (craggy-manager
`docs/model-tiers.md` has the whole design).

| Slot | Meaning |
| --- | --- |
| `low`, `med`, `high` | Tiers, cheapest first. The operator swaps their models at will. |
| `decision` | Checked decisions made for a subsystem or pipeline. |
| `audio` | The default text-to-speech model for voice replies. |
| `embed` | The embedding model. Pinned: vectors from different models can't be compared. |

```go
prices := &pricesheet.Reader{CacheFile: filepath.Join(stateDir, "prices.json")}

sheet := prices.Current(ctx)        // re-fetches when older than an hour
m := sheet.Tier(pricesheet.Low)     // m.ID, m.InUSDPerM, m.OutUSDPerM, m.MaxOutput
cpu, _ := sheet.Cost("gcp.run.vcpu_second")

cfg := config.Defaults()
sheet.Profiles(&cfg)                // fast = low, default = med, deep = high, each with its fallback
provider = model.WithFallback(provider) // so a fallback is asked only when the model is unavailable

priced, _ := sheet.Priced(cmp.Or(res.Fallback, m.ID)) // price a call at the model that answered
```

- **Fallbacks.** A slot's model may carry a `fallback` (`Fallback`): another model, with
  its own prices and limits, that the operator chose to stand in while the
  model is unavailable. "Unavailable" is `model.Unavailable`: OpenRouter's
  404 for a model or provider that is down or has no endpoints, or any 5xx;
  never a bad request, a refusal, a rate limit or an over-long prompt.
  `model.WithFallback(p)` asks a request's `Fallbacks` one at a time on
  exactly those errors (and only before anything streamed), each alone, so
  OpenRouter's own `models` fallback, which also falls back on a moderation
  refusal, is not used; `Response.Fallback` names the fallback that
  answered. `Profiles` sets each profile's `Fallbacks` to its tier's
  fallback and caps its output at the lower of the two models'.
  `SlotOf` and `Priced` find a model by its own ID or its fallback's. `embed`
  never has a fallback: vectors from another model can't be compared.
  `Check` refuses a fallback that is the model itself, unpriced, or on a
  slot not priced per token. `Fallback` is its own type (priced per token,
  no fallback of its own), so a sheet's JSON schema is not recursive.
- **Two formats.** `craggy.prices@2` (`Format`, at `URL`) carries
  fallbacks. Readers built before it refuse any field they don't know, so
  every publish also writes `Legacy()`, the same sheet as
  `craggy.prices@1` without fallbacks, at `URLV1`, with the same version.
  `Verify` reads both.

- **Always a sheet.** Before the first fetch, and whenever nothing better is
  held, a Reader holds `Builtin()`, compiled into this module (version 0). A
  failed fetch keeps what is held and shows in `Status()`. Older signed sheets
  without `decision` and `audio` use the built-in choices until republished.
- **Signed.** A fetched file is used only if its Ed25519 signature checks
  against `TrustedRoots()`. The signature covers `craggy/pricesheet/v1\n` and
  the sheet's exact bytes, so it can't be confused with an event-log head.
- **Never backwards.** A sheet with a lower `version` than the one held is
  refused, so a stale mirror can't roll a tier back.
- **No background work.** `Current` fetches inside the call, bounded by
  `Timeout` (five seconds). A Cloud Run host refreshes during a request.
- **Costs, not charges.** Prices are what things cost Craggy, in US dollars.
  `fx.gbp` is the dollars one pound buys. What a customer is charged stays in
  auth-services and the app.

`Sign` is for the publisher (craggy-manager's prices job), which holds the
signing key.
