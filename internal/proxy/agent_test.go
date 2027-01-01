package proxy

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

const readTool = `{"type":"function","function":{"name":"read","parameters":{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":["integer","null"]}},"required":["path"]}}}`

// one turn of an agent in each api's words: a call and what came back
var dialects = map[string]struct {
	body string
	turn func(id int, name, args, result string) string
	user string
	text string
}{
	"ollama": {
		`{"model":"m","tools":[` + readTool + `],"messages":[%s]}`,
		func(_ int, name, args, result string) string {
			return fmt.Sprintf(`{"role":"assistant","content":"","tool_calls":[{"function":{"name":%q,"arguments":%s}}]},{"role":"tool","tool_name":%q,"content":%q}`, name, args, name, result)
		},
		`{"role":"user","content":"go"}`, `{"role":"assistant","content":"done"}`,
	},
	"openai": {
		`{"model":"m","tools":[` + readTool + `],"messages":[%s]}`,
		func(id int, name, args, result string) string {
			return fmt.Sprintf(`{"role":"assistant","content":null,"tool_calls":[{"id":"c%d","type":"function","function":{"name":%q,"arguments":%q}}]},{"role":"tool","tool_call_id":"c%d","content":%q}`, id, name, args, id, result)
		},
		`{"role":"user","content":"go"}`, `{"role":"assistant","content":"done"}`,
	},
	"responses": {
		`{"model":"m","tools":[{"type":"web_search"},{"type":"function","name":"read","parameters":{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":["integer","null"]}},"required":["path"]}}],"input":[%s]}`,
		func(id int, name, args, result string) string {
			return fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"let me look"}]},{"type":"function_call","call_id":"c%d","name":%q,"arguments":%q},{"type":"function_call_output","call_id":"c%d","output":%q}`, id, name, args, id, result)
		},
		`{"role":"user","content":"go"}`, `{"type":"message","role":"assistant","content":[{"type":"output_text","text":"done"}]}`,
	},
	"anthropic": {
		`{"model":"m","system":[{"type":"text","text":"be brief"}],"tools":[{"type":"web_search_20250305","name":"web_search"},{"name":"read","input_schema":{"type":"object","properties":{"path":{"type":"string"},"limit":{"type":["integer","null"]}},"required":["path"]}}],"messages":[%s]}`,
		func(id int, name, args, result string) string {
			return fmt.Sprintf(`{"role":"assistant","content":[{"type":"text","text":"let me look"},{"type":"tool_use","id":"c%d","name":%q,"input":%s}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c%d","content":%q},{"type":"text","text":"<system-reminder>`+strconv.Itoa(id)+`</system-reminder>"}]}`, id, name, args, id, result)
		},
		`{"role":"user","content":[{"type":"text","text":"go"}]}`, `{"role":"assistant","content":[{"type":"text","text":"done"}]}`,
	},
}

func TestReadTurn(t *testing.T) {
	type step [3]string // name, args, result; empty name for the agent's answer and the next question
	a, b := step{"read", `{"path":"a"}`, "same"}, step{"read", `{"path":"b"}`, "same"}
	z := step{"zap", `{}`, "same"}
	next := step{}
	for _, c := range []struct {
		name  string
		steps []step
		want  Turn
	}{
		{"nothing yet", nil, Turn{}},
		{"one call", []step{a}, Turn{Calls: 1}},
		{"only the last turn counts", []step{{"nope", `{}`, "x"}, a}, Turn{Calls: 1}},
		{"unknown tool", []step{{"nope", `{}`, "x"}}, Turn{Calls: 1, Bad: 1}},
		{"missing argument", []step{{"read", `{}`, "x"}}, Turn{Calls: 1, Bad: 1}},
		{"wrong type", []step{{"read", `{"path":["a"]}`, "x"}}, Turn{Calls: 1, Bad: 1}},
		{"optional ones", []step{{"read", `{"path":"a","limit":5,"other":1}`, "x"}}, Turn{Calls: 1}},
		{"null", []step{{"read", `{"path":"a","limit":null}`, "x"}}, Turn{Calls: 1}},
		{"half a number", []step{{"read", `{"path":"a","limit":2.5}`, "x"}}, Turn{Calls: 1, Bad: 1}},
		{"twice is fine", []step{a, a}, Turn{Calls: 1}},
		{"loop", []step{b, a, a, a}, Turn{Calls: 1, Loop: "read", Times: 3, NewLoop: true}},
		{"still the same loop", []step{a, a, a, a}, Turn{Calls: 1, Loop: "read", Times: 4}},
		{"new results are progress", []step{a, {a[0], a[1], "1"}, {a[0], a[1], "2"}}, Turn{Calls: 1}},
		{"a whole number", []step{{"read", `{"path":"a","limit":5.0}`, "x"}}, Turn{Calls: 1}},
		{"pair", []step{a, b, a, b, a, b}, Turn{Calls: 1, Loop: "read + read", Times: 3, NewLoop: true}},
		{"pair, one turn on", []step{a, z, a, z, a, z, a}, Turn{Calls: 1, Bad: 0, Loop: "read + zap", Times: 3}},
		{"pair, two turns on", []step{z, a, z, a, z, a, z}, Turn{Calls: 1, Bad: 1, Loop: "read + zap", Times: 3}},
		{"asked again", []step{a, next, a, next, a}, Turn{Calls: 1}},
		{"answered", []step{a, a, a, next}, Turn{}},
	} {
		for api, d := range dialects {
			ms := []string{d.user}
			for i, s := range c.steps {
				if s == next {
					ms = append(ms, d.text, d.user)
					continue
				}
				ms = append(ms, d.turn(i, s[0], s[1], s[2]))
			}
			body := fmt.Sprintf(d.body, strings.Join(ms, ","))
			if got, ok := readTurn([]byte(body)); !ok || got != c.want {
				t.Errorf("%s, %s: %+v, want %+v", c.name, api, got, c.want)
			}
		}
	}

	// two calls in one message, results the other way round
	two := `{"tools":[` + readTool + `],"messages":[{"role":"assistant","tool_calls":[
		{"id":"x","function":{"name":"read","arguments":"{\"path\":\"a\"}"}},{"id":"y","function":{"name":"read","arguments":"{broken"}}]},
		{"role":"tool","tool_call_id":"y","content":"1"},{"role":"tool","tool_call_id":"x","content":"2"}]}`
	if got, ok := readTurn([]byte(two)); !ok || got != (Turn{Calls: 2, Bad: 1}) {
		t.Errorf("two calls: %+v", got)
	}
	// the first call was interrupted, its result never came
	o := dialects["ollama"]
	same := o.turn(0, "read", `{"path":"a"}`, "same")
	stopped := fmt.Sprintf(o.body, `{"role":"assistant","tool_calls":[{"function":{"name":"read","arguments":{"path":"z"}}}]},`+o.user+","+same+","+same+","+same)
	if got, _ := readTurn([]byte(stopped)); got != (Turn{Calls: 1, Loop: "read", Times: 3, NewLoop: true}) {
		t.Errorf("after an interrupted call: %+v", got)
	}

	call := func(id int, name, args string) string {
		return fmt.Sprintf(`{"type":"function_call","call_id":"c%d","name":%q,"arguments":%q}`, id, name, args)
	}
	const found = `{"type":"function","name":"find","parameters":{"type":"OBJECT","properties":{"q":{"type":"STRING"},"n":{"type":"int"}},"required":["q"]}}`
	for name, c := range map[string]struct {
		tools, input string
		want         Turn
	}{
		"thinking between calls": {found, `{"type":"reasoning"},` + call(1, "find", `{"q":"a"}`) + `,{"type":"reasoning"},` + call(2, "find", `{"q":"b"}`), Turn{Calls: 2}},
		"text after the call":    {found, call(1, "find", `{"q":"a"}`) + `,{"type":"message","role":"assistant","content":"looking"},{"type":"function_call_output","call_id":"c1","output":"x"}`, Turn{Calls: 1}},
		"namespace":              {`{"type":"namespace","name":"mcp","tools":[` + found + `]}`, call(1, "find", `{"q":"a","n":1}`), Turn{Calls: 1}},
		"namespace, bad call":    {`{"type":"namespace","name":"mcp","tools":[` + found + `]}`, call(1, "find", `{"q":1}`), Turn{Calls: 1, Bad: 1}},
		"tool search":            {`{"type":"tool_search"}`, `{"type":"tool_search_output","tools":[` + found + `]},` + call(1, "find", `{"q":"a"}`), Turn{Calls: 1}},
	} {
		if got, ok := readTurn([]byte(`{"tools":[` + c.tools + `],"input":[` + c.input + `]}`)); !ok || got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}

	for _, body := range []string{``, `{"tools":[`, `{"messages":[{"role":"user","content":"hi"}]}`, `{"tools":[],"messages":[]}`, `{"tools":null}`} {
		if got, ok := readTurn([]byte(body)); ok {
			t.Errorf("%s: %+v", body, got)
		}
	}
	if got, ok := readTurn([]byte(`{"tools":[` + readTool + `],"input":"hi"}`)); !ok || got != (Turn{}) {
		t.Errorf("a plain input: %+v, %v", got, ok)
	}
}

func FuzzReadTurn(f *testing.F) {
	for _, d := range dialects {
		f.Add([]byte(fmt.Sprintf(d.body, d.user+","+d.turn(1, "read", `{"path":"a"}`, "x"))))
	}
	f.Fuzz(func(t *testing.T, b []byte) { readTurn(b) })
}

// The counts go to the model that answered, a reply that breaks off
// doesn't count, and one made of nothing but tool calls does.
func TestAgentThroughProxy(t *testing.T) {
	cut, busy := false, false
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if busy {
			http.Error(w, `{"error":"server busy"}`, http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"model":"alias","choices":[{"delta":{"tool_calls":[{"function":{"name":"read"}}]}}]}`+"\n\n")
		if cut {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer up.Close()
	store := NewStore(8)
	p, err := New(up.URL, store, false)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(p.Handler())
	defer front.Close()

	d := dialects["openai"]
	bad, good := d.turn(1, "nope", `{}`, "x"), d.turn(2, "read", `{"path":"a"}`, "x")
	send := func(turns ...string) {
		t.Helper()
		body := fmt.Sprintf(`{"stream":true,`+d.body[1:], d.user+","+strings.Join(turns, ","))
		resp, err := http.Post(front.URL+"/v1/chat/completions", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	calls := func() int { return store.Agents()["alias"].Calls }
	send(bad)
	eventually(t, 2*time.Second, func() bool { return calls() == 1 })
	cut = true
	send(bad, good)
	cut, busy = false, true
	send(bad, good)
	busy = false
	send(bad, good)
	eventually(t, 2*time.Second, func() bool { return calls() == 2 })
	send(good, good, good)
	eventually(t, 2*time.Second, func() bool { return calls() == 3 })

	a := store.Agents()["alias"]
	a.When = time.Time{}
	if len(store.Agents()) != 1 || a != (Agent{Calls: 3, Bad: 1, Loops: 1, Loop: "read", Times: 3}) {
		t.Errorf("%+v", store.Agents())
	}
	text := store.PromText()
	for _, want := range []string{
		`mtop_tool_calls_total{model="alias",valid="true"} 2`,
		`mtop_tool_calls_total{model="alias",valid="false"} 1`,
		`mtop_agent_loops_total{model="alias"} 1`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("no %s in\n%s", want, text)
		}
	}
}

func BenchmarkReadTurn(b *testing.B) {
	d := dialects["openai"]
	var ms []string
	for i := range 100 {
		ms = append(ms, d.turn(i, "read", `{"path":"a"}`, strings.Repeat("some code\n", 100)))
	}
	body := []byte(fmt.Sprintf(d.body, strings.Join(ms, ",")))
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		readTurn(body)
	}
}
