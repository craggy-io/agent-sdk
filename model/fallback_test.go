package model_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/craggy-io/agent-sdk/model"
)

// byModel answers each model with its scripted error, or a text naming it.
type byModel struct {
	errs   map[string]error
	stream map[string]bool // stream a delta before failing
	asked  []model.Request
}

func (p *byModel) Sample(_ context.Context, req model.Request, onDelta func(model.Delta)) (model.Response, error) {
	p.asked = append(p.asked, req)
	if p.stream[req.Model] && onDelta != nil {
		onDelta(model.Delta{Kind: "text", Text: "partial"})
	}
	if err := p.errs[req.Model]; err != nil {
		return model.Response{}, err
	}
	return model.Response{Item: model.Item{Kind: model.KindAssistant, Text: req.Model}, ServedModel: req.Model + "-20261201"}, nil
}

func (p *byModel) Model(_ context.Context, id string) (model.ModelInfo, error) {
	return model.ModelInfo{ID: id}, nil
}

func TestUnavailable(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&model.Error{Status: 404, Message: "Provider returned error"}, true},
		{&model.Error{Status: 404, Message: "No endpoints found for meta/x"}, true},
		{&model.Error{Status: 500}, true},
		{&model.Error{Status: 502, Transient: true}, true},
		{&model.Error{Status: 503}, true},
		{fmt.Errorf("sampling: %w", &model.Error{Status: 504}), true},
		{&model.Error{Message: "No endpoints found matching your data policy"}, true},
		{&model.Error{Status: 400, Message: "response_format is invalid"}, false},
		{&model.Error{Status: 403, Message: "flagged by moderation"}, false},
		{&model.Error{Status: 401}, false},
		{&model.Error{Status: 402}, false},
		{&model.Error{Status: 429, Transient: true}, false},
		{&model.Error{Status: 500, ContextExceeded: true}, false},
		{&model.Error{Message: "content refused"}, false},
		{context.Canceled, false},
		{errors.New("connection reset"), false},
		{nil, false},
	} {
		if got := model.Unavailable(c.err); got != c.want {
			t.Errorf("Unavailable(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}

func TestWithFallbackOnlyWhenUnavailable(t *testing.T) {
	down := &model.Error{Status: 404, Message: "Provider returned error"}
	req := model.Request{Model: "meta/main", Fallbacks: []string{"deepseek/fb"}, MaxOutputTokens: 9}

	// Main answers: no fallback, and the inner provider never sees Fallbacks.
	p := &byModel{}
	res, err := model.WithFallback(p).Sample(context.Background(), req, nil)
	if err != nil || res.Fallback != "" || res.Item.Text != "meta/main" || len(p.asked) != 1 || p.asked[0].Fallbacks != nil {
		t.Fatalf("main answering: res=%+v err=%v asked=%+v", res, err, p.asked)
	}

	// Main down: the fallback answers, alone, with the rest of the request.
	p = &byModel{errs: map[string]error{"meta/main": down}}
	res, err = model.WithFallback(p).Sample(context.Background(), req, nil)
	if err != nil || res.Fallback != "deepseek/fb" || res.Item.Text != "deepseek/fb" {
		t.Fatalf("main down: res=%+v err=%v", res, err)
	}
	if len(p.asked) != 2 || p.asked[1].Model != "deepseek/fb" || p.asked[1].Fallbacks != nil || p.asked[1].MaxOutputTokens != 9 {
		t.Fatalf("asked %+v", p.asked)
	}

	// A bad request or a refusal is not passed to the fallback.
	for _, e := range []error{&model.Error{Status: 400}, &model.Error{Status: 403}, &model.Error{Status: 429, Transient: true}} {
		p = &byModel{errs: map[string]error{"meta/main": e}}
		if _, err := model.WithFallback(p).Sample(context.Background(), req, nil); !errors.Is(err, e) || len(p.asked) != 1 {
			t.Fatalf("%v: err=%v asked=%d", e, err, len(p.asked))
		}
	}

	// Both down: the fallback's error comes back.
	fbDown := &model.Error{Status: 503}
	p = &byModel{errs: map[string]error{"meta/main": down, "deepseek/fb": fbDown}}
	if _, err := model.WithFallback(p).Sample(context.Background(), req, nil); !errors.Is(err, fbDown) || len(p.asked) != 2 {
		t.Fatalf("both down: err=%v asked=%d", err, len(p.asked))
	}

	// A failure after streaming part of an answer isn't retried elsewhere.
	p = &byModel{errs: map[string]error{"meta/main": down}, stream: map[string]bool{"meta/main": true}}
	var deltas int
	if _, err := model.WithFallback(p).Sample(context.Background(), req, func(model.Delta) { deltas++ }); !errors.Is(err, down) || len(p.asked) != 1 || deltas != 1 {
		t.Fatalf("streamed: err=%v asked=%d deltas=%d", err, len(p.asked), deltas)
	}

	// No fallbacks: the request passes through as it is.
	p = &byModel{errs: map[string]error{"meta/main": down}}
	if _, err := model.WithFallback(p).Sample(context.Background(), model.Request{Model: "meta/main"}, nil); !errors.Is(err, down) || len(p.asked) != 1 {
		t.Fatalf("no fallbacks: err=%v", err)
	}
}
