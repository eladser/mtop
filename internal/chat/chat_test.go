package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var readTool = []Tool{{Name: "read_file", Desc: "Read a file",
	Params: json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)}}

// serve answers every request with body and hands back what was sent.
func serve(t *testing.T, code int, body string) (string, *map[string]any) {
	t.Helper()
	sent := &map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, sent)
		(*sent)["_path"] = r.URL.Path
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, sent
}

// The recordings are real streams with most of the thinking cut out:
// Ollama 0.32.13 on both routes and llama-server b13044, qwen3 0.6B.
func TestRecordedStreams(t *testing.T) {
	for _, c := range []struct {
		file    string
		ollama  bool
		prompt  int
		out     int
		timings bool
	}{
		{"ollama.ndjson", true, 134, 143, true},
		{"ollama.sse", false, 134, 143, false},
		{"llamacpp.sse", false, 151, 103, true},
	} {
		t.Run(c.file, func(t *testing.T) {
			b, err := os.ReadFile("testdata/" + c.file)
			if err != nil {
				t.Fatal(err)
			}
			url, _ := serve(t, 200, string(b))
			cl := Client{Base: url, Ollama: c.ollama}
			r, err := cl.Chat(context.Background(), Opts{Model: "m"}, []Msg{{Role: "user", Content: "hi"}}, readTool)
			if err != nil {
				t.Fatal(err)
			}
			if len(r.Calls) != 1 || r.Calls[0].Name != "read_file" || r.Calls[0].ID == "" {
				t.Fatalf("calls %+v", r.Calls)
			}
			var a struct{ Path string }
			if json.Unmarshal([]byte(r.Calls[0].Args), &a) != nil || a.Path != "cart.js" {
				t.Fatalf("args %q", r.Calls[0].Args)
			}
			if !strings.HasPrefix(r.Thinking, "Okay, the") {
				t.Fatalf("thinking %q", r.Thinking)
			}
			if r.PromptTk != c.prompt || r.OutTk != c.out || r.Cut {
				t.Fatalf("prompt %d out %d cut %v", r.PromptTk, r.OutTk, r.Cut)
			}
			if (r.Prefill > 0) != c.timings || (c.timings && r.Decode < 200) {
				t.Fatalf("prefill %f decode %f", r.Prefill, r.Decode)
			}
		})
	}
}

// Arguments in pieces, on servers that count calls their own way.
func TestCallPieces(t *testing.T) {
	piece := func(i int, id, name, args string) string {
		return fmt.Sprintf(`data: {"choices":[{"delta":{"tool_calls":[{"index":%d,"id":%q,"function":{"name":%q,"arguments":%q}}]}}]}`+"\n", i, id, name, args)
	}
	for name, second := range map[string]int{"from one": 2, "always zero": 0} {
		first := min(second, 1)
		url, _ := serve(t, 200, piece(first, "a", "x", "{")+piece(first, "", "", "}")+
			piece(second, "b", "y", `{"k":`)+piece(second, "", "", "1}")+"data: [DONE]\n")
		r, err := (&Client{Base: url}).Chat(context.Background(), Opts{}, nil, nil)
		want := []Call{{"a", "x", "{}"}, {"b", "y", `{"k":1}`}}
		if err != nil || !slices.Equal(r.Calls, want) {
			t.Errorf("%s: %v %+v", name, err, r.Calls)
		}
	}
}

func TestDoneMeansDone(t *testing.T) {
	hold := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"message":{"content":"hi"},"done":true}`+"\n")
		w.(http.Flusher).Flush()
		<-hold
	}))
	defer srv.Close()
	defer close(hold)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if r, err := (&Client{Base: srv.URL, Ollama: true}).Chat(ctx, Opts{}, nil, nil); err != nil || r.Content != "hi" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestParallelCallsWithTheSameIndex(t *testing.T) {
	url, _ := serve(t, 200, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"x","arguments":"{}"}}]}}]}
data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"y","arguments":"{}"}}]}}]}
data: [DONE]
`)
	r, err := (&Client{Base: url}).Chat(context.Background(), Opts{}, nil, nil)
	if err != nil || len(r.Calls) != 2 || r.Calls[1].Name != "y" || r.Calls[0].Args != "{}" {
		t.Fatalf("%v %+v", err, r.Calls)
	}
}

func TestErrors(t *testing.T) {
	for _, c := range []struct {
		name   string
		ollama bool
		code   int
		body   string
		noTool bool
		want   string
	}{
		{"ollama no tools", true, 400, `{"error":"registry.ollama.ai/library/smollm2:135m does not support tools"}`, true, "smollm2"},
		{"llama.cpp without jinja", false, 500, `{"error":{"code":500,"message":"tools param requires --jinja flag"}}`, true, "--jinja"},
		{"missing model", true, 404, `{"error":"model 'x' not found"}`, false, "not found"},
		{"plain text", false, 502, "bad gateway", false, "bad gateway"},
		{"mid-stream, ollama", true, 200, `{"error":"runner died"}`, false, "runner died"},
		{"mid-stream, sse", false, 200, `data: {"error":{"message":"slot gone"}}`, false, "slot gone"},
		{"mid-stream, error line", false, 200, `error: {"message":"out of slots"}`, false, "out of slots"},
		{"stream cut short", false, 200, `data: {"choices":[{"delta":{"content":"hal"}}]}`, false, "unexpected EOF"},
	} {
		t.Run(c.name, func(t *testing.T) {
			url, _ := serve(t, c.code, c.body)
			_, err := (&Client{Base: url, Ollama: c.ollama}).Chat(context.Background(), Opts{}, nil, readTool)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v", err)
			}
			if errors.Is(err, ErrNoTools) != c.noTool {
				t.Fatalf("ErrNoTools = %v for %v", !c.noTool, err)
			}
		})
	}
}

// The next turn sends the call and its result back, in each server's shape.
func TestHistory(t *testing.T) {
	msgs := []Msg{
		{Role: "user", Content: "go"},
		{Role: "assistant", Thinking: "hm", Calls: []Call{{ID: "a", Name: "read_file", Args: `{"path":"x"}`}, {ID: "b", Name: "read_file", Args: `{"path":`}}},
		{Role: "tool", Content: "text", CallID: "a", Name: "read_file"},
	}
	fn := func(sent map[string]any, i int) map[string]any {
		m := sent["messages"].([]any)[1].(map[string]any)
		return m["tool_calls"].([]any)[i].(map[string]any)["function"].(map[string]any)
	}

	url, sent := serve(t, 200, `{"done":true}`)
	if _, err := (&Client{Base: url, Ollama: true}).Chat(context.Background(), Opts{Ctx: 8192, MaxTok: 5}, msgs, readTool); err != nil {
		t.Fatal(err)
	}
	s := *sent
	if o := s["options"].(map[string]any); s["_path"] != "/api/chat" || o["num_ctx"] != 8192.0 || o["num_predict"] != 5.0 {
		t.Fatalf("%v", s)
	}
	if a := fn(s, 0)["arguments"].(map[string]any); a["path"] != "x" {
		t.Fatalf("ollama wants an object, sent %v", a)
	}
	if a := fn(s, 1)["arguments"].(map[string]any); len(a) != 0 {
		t.Fatalf("broken args went back: %v", a)
	}
	if m := s["messages"].([]any)[2].(map[string]any); m["tool_name"] != "read_file" {
		t.Fatalf("%v", m)
	}

	url, sent = serve(t, 200, "data: [DONE]\n")
	if _, err := (&Client{Base: url + "/v1/"}).Chat(context.Background(), Opts{}, msgs, readTool); err != nil {
		t.Fatal(err)
	}
	s = *sent
	if s["_path"] != "/v1/chat/completions" || fn(s, 0)["arguments"] != `{"path":"x"}` || fn(s, 1)["arguments"] != "{}" {
		t.Fatalf("%v", s)
	}
	if m := s["messages"].([]any)[2].(map[string]any); m["tool_call_id"] != "a" {
		t.Fatalf("%v", m)
	}
}
