package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// both cut down from real replies, 2027-01-01
const (
	ollamaMessages = `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"qwen3:8b","content":[],"usage":{"input_tokens":32,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Okay"}}

event: content_block_delta
data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"reading"}}

event: content_block_delta
data: {"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"file_path\":\"a.txt\"}"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"input_tokens":578,"cache_read_input_tokens":12165,"output_tokens":191}}

event: message_stop
data: {"type":"message_stop"}

`
	llamacppMessages = `event: message_start
data: {"type":"message_start","message":{"id":"chatcmpl-1","type":"message","role":"assistant","content":[],"model":"qwen3:8b","stop_reason":null,"stop_sequence":null,"usage":{"cache_read_input_tokens":3,"input_tokens":149,"output_tokens":0}}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"Okay"}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"output_tokens":111},"timings":{"cache_n":3,"prompt_n":149,"predicted_n":111,"predicted_ms":151.9,"predicted_per_second":724.5}}

event: message_stop
data: {"type":"message_stop"}

`
)

func TestMessages(t *testing.T) {
	upTo := func(s, end string) string { return s[:strings.Index(s, end)] }
	tests := []struct {
		name, body          string
		prompt, cached, out int // cached -1: the server didn't say
		tokSec              float64
		guess               bool
	}{
		{name: "ollama", body: ollamaMessages, prompt: 12743, cached: 12165, out: 191},
		{name: "llama.cpp", body: llamacppMessages, prompt: 152, cached: 3, out: 111, tokSec: 724.5},
		{name: "plain", body: `{"id":"msg_1","type":"message","role":"assistant","model":"qwen3:8b","content":[{"type":"thinking","thinking":"Okay"},{"type":"text","text":"reading"}],"usage":{"input_tokens":1,"cache_read_input_tokens":134,"output_tokens":138}}`, prompt: 135, cached: 134, out: 138},
		{name: "cache writes", body: `{"type":"message","model":"qwen3:8b","content":[],"usage":{"input_tokens":10,"cache_creation_input_tokens":90,"output_tokens":5}}`, prompt: 100, cached: -1, out: 5},
		{name: "broke off", body: upTo(ollamaMessages, "event: message_delta"), prompt: 32, cached: -1, out: 2, guess: true},
		{name: "no message_stop", body: upTo(ollamaMessages, "event: message_stop"), prompt: 12743, cached: 12165, out: 191},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tt.body) }))
			defer up.Close()
			store := NewStore(4)
			store.SetModels([]ModelInfo{{Name: "qwen3:8b", Ctx: 40960}})
			p, err := New(up.URL, store, true)
			if err != nil {
				t.Fatal(err)
			}
			front := httptest.NewServer(p.Handler())
			defer front.Close()

			ask := `{"model":"qwen3:8b","stream":true,"messages":[{"role":"user","content":[{"type":"text","text":"read a.txt"}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c1","content":"17"}]}]}`
			if got := post(t, front.URL+"/v1/messages?beta=true", ask); got != tt.body {
				t.Fatalf("client got %q", got)
			}
			eventually(t, 2*time.Second, func() bool { return len(store.Recent(1)) == 1 })
			if n := len(store.Flights()); n != 0 {
				t.Errorf("%d still live", n)
			}
			r := store.Recent(2)[0]
			cached := -1
			if r.Cached != nil {
				cached = *r.Cached
			}
			if r.PromptTk != tt.prompt || cached != tt.cached || r.OutTk != tt.out || r.Estimated != tt.guess {
				t.Errorf("prompt %d cached %d out %d guess %v, want %d %d %d %v", r.PromptTk, cached, r.OutTk, r.Estimated, tt.prompt, tt.cached, tt.out, tt.guess)
			}
			if tt.tokSec > 0 && r.TokSec != tt.tokSec {
				t.Errorf("%.1f tok/s, want %.1f", r.TokSec, tt.tokSec)
			}
			if r.Model != "qwen3:8b" || r.Ctx != 40960 || r.Prompt != "read a.txt" {
				t.Errorf("model %q ctx %d prompt %q", r.Model, r.Ctx, r.Prompt)
			}
			if tt.name == "ollama" && (r.Completion != "reading" || r.Thinking != "Okay") {
				t.Errorf("captured %q, thinking %q", r.Completion, r.Thinking)
			}
		})
	}

	// counting tokens isn't a request to the model
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"input_tokens":9}`) }))
	defer up.Close()
	store := NewStore(4)
	post(t, proxyFor(t, up.URL, store).URL+"/v1/messages/count_tokens", `{"model":"m"}`)
	if len(store.Recent(1)) != 0 {
		t.Error("count_tokens was recorded")
	}
}
