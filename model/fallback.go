package model

import (
	"context"
	"errors"
	"strings"
)

// Unavailable reports whether a Sample error says the model can't be had
// right now, rather than that the request was wrong: OpenRouter's 404 for a
// model or provider that is down or has no endpoints, and any 5xx. A bad
// request, a refusal (moderation's 403), a rate limit, an exhausted key or
// credit, an over-long prompt and a cancelled context are not: another
// model would be asked the same thing for the same answer, or the caller has
// to act.
func Unavailable(err error) bool {
	var merr *Error
	if !errors.As(err, &merr) || merr == nil || merr.ContextExceeded {
		return false
	}
	switch {
	case merr.Status == 404 || merr.Status >= 500 && merr.Status <= 599:
		return true
	case merr.Status == 0:
		// An in-stream error with no HTTP status: only OpenRouter's own
		// words for a model with nowhere to run.
		return strings.Contains(strings.ToLower(merr.Message), "no endpoints found")
	}
	return false
}

// WithFallback returns a provider that tries a request's Fallbacks one at a
// time, in order, only while the model before failed as Unavailable and had
// streamed nothing. Each attempt goes to inner with that model alone (no
// Fallbacks), so a router's own fallback, which also falls back on a
// refusal, is never used. The Response of a fallback's answer names it in
// Fallback; an error is the last attempt's. A request without Fallbacks is
// inner's alone.
func WithFallback(inner Provider) Provider { return fallbackProvider{inner} }

type fallbackProvider struct{ inner Provider }

func (p fallbackProvider) Sample(ctx context.Context, req Request, onDelta func(Delta)) (Response, error) {
	if len(req.Fallbacks) == 0 {
		return p.inner.Sample(ctx, req, onDelta)
	}
	models := append([]string{req.Model}, req.Fallbacks...)
	for i, m := range models {
		r := req
		r.Model, r.Fallbacks = m, nil
		streamed := false
		forward := onDelta
		if onDelta != nil {
			forward = func(d Delta) { streamed = true; onDelta(d) }
		}
		res, err := p.inner.Sample(ctx, r, forward)
		if err == nil {
			if i > 0 {
				res.Fallback = m
			}
			return res, nil
		}
		if i == len(models)-1 || streamed || ctx.Err() != nil || !Unavailable(err) {
			return res, err
		}
	}
	panic("unreachable")
}

func (p fallbackProvider) Model(ctx context.Context, id string) (ModelInfo, error) {
	return p.inner.Model(ctx, id)
}
