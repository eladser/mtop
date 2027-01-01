package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCachedTokens(t *testing.T) {
	sse := func(s ...string) string { return "data: " + strings.Join(s, "\n\ndata: ") + "\n\n" }
	tests := []struct {
		name, path, body string
		prompt, cached   int // cached -1: the server didn't say
	}{
		{"ollama", "/api/chat", `{"model":"m","done":true,"prompt_eval_count":12743,"prompt_eval_cached_count":12165,"eval_count":5}`, 12743, 12165},
		{"ollama, nothing cached", "/api/chat", `{"model":"m","done":true,"prompt_eval_count":900,"prompt_eval_cached_count":0,"eval_count":5}`, 900, 0},
		{"ollama before it reported it", "/api/chat", `{"model":"m","done":true,"prompt_eval_count":900,"eval_count":5}`, 900, -1},
		{"openai", "/v1/chat/completions", `{"model":"m","usage":{"prompt_tokens":900,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":850}}}`, 900, 850},
		{"openai, null details", "/v1/chat/completions", `{"model":"m","usage":{"prompt_tokens":900,"completion_tokens":5,"prompt_tokens_details":null}}`, 900, -1},
		{"openai stream", "/v1/chat/completions", sse(`{"model":"m","choices":[{"delta":{"content":"hi"}}]}`, `{"model":"m","choices":[],"usage":{"prompt_tokens":900,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":850}}}`, `[DONE]`), 900, 850},
		{"llama.cpp timings, no usage", "/v1/chat/completions", sse(`{"model":"m","choices":[{"delta":{"content":"hi"}}]}`, `{"model":"m","choices":[],"timings":{"prompt_n":9,"cache_n":40,"predicted_n":4,"predicted_per_second":50}}`, `[DONE]`), 49, 40},
		{"llama.cpp timings next to usage", "/v1/chat/completions", `{"model":"m","usage":{"prompt_tokens":49,"completion_tokens":4},"timings":{"prompt_n":9,"cache_n":40,"predicted_n":4,"predicted_per_second":50}}`, 49, 40},
		{"llama.cpp without cache_n", "/v1/chat/completions", sse(`{"model":"m","choices":[],"timings":{"prompt_n":9,"predicted_n":4,"predicted_per_second":50}}`, `[DONE]`), 9, -1},
		{"responses", "/v1/responses", `{"model":"m","usage":{"input_tokens":900,"output_tokens":5,"input_tokens_details":{"cached_tokens":850}}}`, 900, 850},
		{"responses stream", "/v1/responses", sse(`{"type":"response.completed","response":{"model":"m","usage":{"input_tokens":900,"output_tokens":5,"input_tokens_details":{"cached_tokens":850}}}}`), 900, 850},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tt.body) }))
			defer up.Close()
			store := NewStore(4)
			front := proxyFor(t, up.URL, store)
			if got := post(t, front.URL+tt.path, `{"model":"m","stream":true}`); got != tt.body {
				t.Fatalf("client got %q", got)
			}
			rs := store.Recent(1)
			if len(rs) != 1 {
				t.Fatal("not recorded")
			}
			got := -1
			if rs[0].Cached != nil {
				got = *rs[0].Cached
			}
			if rs[0].PromptTk != tt.prompt || got != tt.cached {
				t.Errorf("prompt %d cached %d, want %d and %d", rs[0].PromptTk, got, tt.prompt, tt.cached)
			}
		})
	}
}

// Requests that don't report a cached count can't pull the share down.
func TestCachedTotals(t *testing.T) {
	n := func(v int) *int { return &v }
	s := NewStore(2)
	s.Add(Request{Model: "a", PromptTk: 1000, Cached: n(0)})
	s.Add(Request{Model: "a", PromptTk: 1000, Cached: n(999)})
	s.Add(Request{Model: "a", PromptTk: 5000})
	s.Add(Request{Model: "quiet", PromptTk: 10})
	text := s.PromText()
	if want := "mtop_tokens_cached_total{model=\"a\"} 999\n"; !strings.Contains(text, want) {
		t.Errorf("no %q in\n%s", want, text)
	}
	if strings.Contains(text, `mtop_tokens_cached_total{model="quiet"}`) {
		t.Error("a model with no cached count got one")
	}

	s = NewStore(8)
	s.Add(Request{Model: "a", PromptTk: 1000, Cached: n(0)})
	s.Add(Request{Model: "a", PromptTk: 1000, Cached: n(999)})
	s.Add(Request{Model: "a", PromptTk: 5000})
	s.Add(Request{Model: "quiet", PromptTk: 10})
	for _, m := range s.ByModel() {
		if want := map[string]int{"a": 49, "quiet": -1}[m.Model]; m.Cached != want {
			t.Errorf("%s: cached %d%%, want %d", m.Model, m.Cached, want)
		}
	}
}
