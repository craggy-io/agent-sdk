# model

The provider seam and the shared vocabulary: `Item` (one transcript
entry), `Tool`, `ToolResult`, `Request`/`Response`/`Usage`, `Delta`
(streaming), `Provider` (`Sample` plus `Model`), `FilterSpec` (tool
filters: include/exclude globs, max-effect cap, allow list), and the
coded tool-error envelope (`model.Errorf`, `Code*`) whose JSON shape
matches the capability registry's, so the model sees one vocabulary.

`Sample` streams deltas but the response item is complete only when
it returns; providers must not hand back partial tool calls as final.
Usage carries token counts and `CostUSD` (0 when a provider does not
price). `CallerInfo` mirrors the registry `Caller` without importing
it; `host` converts at the registry boundary.

`Unavailable(err)` says a Sample error means the model can't be had now
(a 404 for a model or provider that is down or has no endpoints, or any
5xx), not that the request was wrong or refused. `WithFallback(p)` asks a
request's `Fallbacks` in turn on exactly those errors, each alone and
only before anything streamed, and names the one that answered in
`Response.Fallback`; the price sheet's tier fallbacks are meant for it.

## Direct OpenAI

Use `openai.NewResponses(key)` for stateless streaming Responses requests.
`openai.New(key)` continues to use Chat Completions. Both accept the same
HTTP options. Pass assistant items back intact before the tool results.
The Responses client retains encrypted reasoning in Reasoning.Details
for replay and never streams reasoning text. Set Reasoning.Effort explicitly
when needed. Seed, enabled, reasoning token limits, custom cache policies
and router preferences are rejected. The client makes one attempt.

Set `Request.WebSearch` to `&model.WebSearch{}` for a dedicated OpenAI
Responses request requiring one [native web search](https://developers.openai.com/api/docs/guides/tools-web-search/).
An optional `AllowedDomains` list takes up to 100 bare domains. The request
cannot mix function tools or parallel dispatch with the hosted search.
The Chat Completions and Anthropic clients reject this option.

`Response.WebSources` lists consulted URLs. `Response.WebCitations` contains
the inline URL annotations for `Item.Text` with character offsets. Preserve
these links when presenting the answer. Search results are untrusted.
Use `Usage.WebSearchCalls` for per-call pricing in addition to model token
usage. The count comes from terminal search items, including those in failed
or incomplete responses. An interrupted stream with no terminal usage has
unknown cost.
