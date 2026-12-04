package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSpentFollowsPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "" {
			_, _ = io.WriteString(w, `{"data":[{"results":[{"amount":{"value":1.25}}]}],"has_more":true,"next_page":"p2"}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[{"results":[{"amount":{"value":0.75}},{"amount":{"value":1}}]}],"has_more":false}`)
	}))
	defer srv.Close()
	got, err := Spent(context.Background(), "k", srv.URL, time.Now().AddDate(0, 0, -3))
	if err != nil || got != 3 {
		t.Fatalf("%v %v", got, err)
	}
}
