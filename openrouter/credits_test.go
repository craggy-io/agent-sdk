package openrouter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCredits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/credits" {
			t.Errorf("path %s", r.URL.Path)
		}
		_, _ = io.WriteString(w, `{"data":{"total_credits":50,"total_usage":12.5}}`)
	}))
	defer srv.Close()
	got, err := New("k", WithBaseURL(srv.URL)).Credits(context.Background())
	if err != nil || got.Left() != 37.5 {
		t.Fatalf("%+v %v", got, err)
	}
}
