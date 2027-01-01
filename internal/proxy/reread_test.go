package proxy

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type j = map[string]any

func text(tag string, n int) string {
	var sb strings.Builder
	for i := range n {
		fmt.Fprintf(&sb, "%s rule %d says keep it short.\n", tag, i)
	}
	return sb.String()
}

func TestReread(t *testing.T) {
	// about 12k tokens of system prompt at 4 bytes each, and 4k of tools
	sys, tool := text("main", 1600), func(name, more string) j {
		return j{"name": name, "description": text(name, 260) + more}
	}
	tools := []any{tool("read", ""), tool("edit", "")}
	user := func(s string) j { return j{"role": "user", "content": s} }
	bot := func(s string) j { return j{"role": "assistant", "content": s} }
	body := func(sys any, tools []any, msgs ...any) j { return j{"system": sys, "tools": tools, "messages": msgs} }
	long := text("file", 1000)
	talk := []any{user("go"), bot("reading"), user(long), bot("ok")}
	with := func(ms []any, more ...any) []any { return append(append([]any{}, ms...), more...) }
	mark := func(s string) j {
		return j{"role": "user", "content": []any{j{"type": "text", "text": s, "cache_control": j{"type": "ephemeral"}}}}
	}
	pruned := with(talk, user("next"))
	pruned[1] = bot("(cleared)")

	first := body(sys, tools, talk...)
	for _, tt := range []struct {
		name   string
		before []j
		now    j
		cached int // percent of the prompt
		why    string
	}{
		{"first ever", nil, first, 0, ""},
		{"appended and reused", []j{first}, body(sys, tools, with(talk, user("next"))...), 97, ""},
		{"a long new message", []j{first}, body(sys, tools, with(talk, user(text("other", 3000)))...), 50, ""},
		{"clock on top", []j{body("Now 10:01:07.\n"+sys, tools, user("a"))}, body("Now 10:02:44.\n"+sys, tools, user("a")), 0, SystemChanged},
		{"clock below, tools after it", []j{body(sys+"Now 10:01:07.\n", tools, talk...)}, body(sys+"Now 10:02:44.\n", tools, talk...), 48, SystemChanged},
		{"clock, in a new session", []j{body("v1.aaa\n"+sys, tools, user("a"))}, body("v1.bbb\n"+sys, tools, user("something else")), 0, SystemChanged},
		{"system in blocks", []j{body([]any{j{"type": "text", "text": "v.aaa\n"}, j{"type": "text", "text": sys}}, tools, user("a"))},
			body([]any{j{"type": "text", "text": "v.bbb\n"}, j{"type": "text", "text": sys, "cache_control": j{"type": "ephemeral"}}}, tools, user("a")), 0, SystemChanged},
		{"a tool changed", []j{first}, body(sys, []any{tool("read", "now with more"), tool("edit", "")}, talk...), 48, ToolsChanged},
		{"a tool added in front", []j{first}, body(sys, with([]any{tool("ask", "")}, tools...), talk...), 48, ToolsChanged},
		{"old message rewritten", []j{first}, body(sys, tools, pruned...), 60, MessageChanged},
		{"last message edited", []j{body(sys, tools, user("go"), bot("ok"), user("a"))}, body(sys, tools, user("go"), bot("ok"), user("b")), 99, ""},
		{"nothing changed, not reused", []j{first}, body(sys, tools, with(talk, user("next"))...), 0, NotReused},
		{"system message added, not reused", []j{first}, body(sys, tools, with(talk, j{"role": "system", "content": "be kind"}, user("next"))...), 30, SystemAdded},
		{"system message added, reused", []j{first}, body(sys, tools, with(talk, j{"role": "system", "content": "be kind"}, user("next"))...), 97, ""},
		{"marks moved, not reused", []j{body(sys, tools, user("go"), bot("ok"), mark("b"))}, body(sys, tools, user("go"), bot("ok"), user("b"), bot("ok"), mark("c")), 0, NotReused},
		{"another agent, same tools", []j{first}, body(text("helper", 1600), tools, user("a")), 0, ""},
		{"another agent, other tools", []j{first}, body(text("helper", 1600), []any{tool("search", "")}, user("a")), 0, ""},
		{"own turn from before the other agent", []j{first, body(text("helper", 1600), tools, user("a"))}, body(sys, tools, with(talk, user("next"))...), 95, ""},
		{"pushed out by the other agent", []j{first, body(text("helper", 1600), tools, user("a"))}, body(sys, tools, with(talk, user("next"))...), 0, NotReused},
		{"compacted", []j{first}, body(sys, tools, user(text("summary", 1000))), 60, ""},
		{"short", []j{body("v1.\nBe brief.", nil, user("a"))}, body("v2.\nBe brief.", nil, user("a")), 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, now := NewStore(8), time.Now()
			ask := func(b j, pct int, at time.Time) Request {
				raw, _ := json.Marshal(b)
				sh, ok := readShape(raw)
				if !ok {
					t.Fatal("no shape")
				}
				n := len(raw) / 4
				c := n * pct / 100
				r := Request{Model: "m", When: at.Add(time.Second), PromptTk: n, Cached: &c}
				r.Reread, r.Why = s.reread(r, sh, at)
				return r
			}
			for i, b := range tt.before {
				ask(b, 0, now.Add(time.Duration(i-10)*time.Minute))
			}
			r := ask(tt.now, tt.cached, now)
			if r.Why != tt.why || (r.Reread > 0) != (tt.why != "") || r.Reread > r.PromptTk-*r.Cached {
				t.Errorf("read %d of %d again: %q, want %q", r.Reread, r.PromptTk, r.Why, tt.why)
			}
		})
	}
}

// The same conversation in each api's words.
func TestShapeDialects(t *testing.T) {
	sys, hi := `Be brief. Always.`, `{"role":"user","content":"hi"}`
	for name, body := range map[string]string{
		"ollama":             `{"tools":[{"name":"a"}],"messages":[{"role":"system","content":"` + sys + `"},` + hi + `]}`,
		"openai":             `{"tools":[{"name":"a"}],"messages":[{"role":"developer","content":[{"type":"text","text":"` + sys + `"}]},` + hi + `]}`,
		"anthropic":          `{"tools":[{"name":"a", "cache_control": {"type": "ephemeral"}}],"system":"` + sys + `","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`,
		"responses":          `{"tools":[{"name":"a"}],"instructions":"` + sys + `","input":[{"role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
		"responses, in list": `{"tools":[{"name":"a"}],"input":[{"role":"system","content":"` + sys + `"},` + hi + `]}`,
	} {
		sh, ok := readShape([]byte(body))
		if !ok || len(sh.sys) != 2 || len(sh.tools) != 1 || len(sh.msgs) != 1 {
			t.Errorf("%s: %v %+v", name, ok, sh)
			continue
		}
		if sh.sys[0] != newPiece("Be brief.") || sh.tools[0] != newPiece(`{"name":"a"}`) || sh.msgs[0] != newPiece(msgKey([]byte(hi))) {
			t.Errorf("%s differs", name)
		}
	}
	if sh, ok := readShape([]byte(`{"input":"hi"}`)); !ok || len(sh.msgs) != 1 {
		t.Errorf("plain input: %v %+v", ok, sh)
	}
	for _, body := range []string{``, `{`, `{"prompt":"hi"}`, `{"messages":[]}`, `{"input":null}`, `[]`} {
		if sh, ok := readShape([]byte(body)); ok && len(sh.msgs) > 0 && sh.msgs[0].size > 4 {
			t.Errorf("%s: %+v", body, sh)
		}
	}
	// the words in a message aren't a mark
	quoted := `{"content":"\"cache_control\":{\"a\":1}"}`
	if got := string(uncached([]byte(quoted))); got != quoted {
		t.Error(got)
	}
}

func TestRereadForgets(t *testing.T) {
	raw, _ := json.Marshal(j{"system": text("main", 2000), "messages": []any{j{"role": "user", "content": "a"}}})
	sh, _ := readShape(raw)
	none, t0 := 0, time.Now()
	r := Request{Model: "m", When: t0, PromptTk: 15000, Cached: &none}
	for name, c := range map[string]struct {
		between func(*Store)
		load    time.Duration
		started time.Duration
		want    string
	}{
		"still loaded":          {func(s *Store) { s.SetModels([]ModelInfo{{Name: "m", Ctx: 32768}, {Name: "new"}}) }, 0, 0, NotReused},
		"unloaded":              {func(s *Store) { s.SetModels(nil) }, 0, 0, ""},
		"back with another ctx": {func(s *Store) { s.SetModels([]ModelInfo{{Name: "m", Ctx: 4096}}) }, 0, 0, ""},
		"ollama had to load it": {func(*Store) {}, 3 * time.Second, 0, ""},
		"sent at the same time": {func(*Store) {}, 0, -time.Minute, ""},
	} {
		s := NewStore(4)
		s.SetModels([]ModelInfo{{Name: "m", Ctx: 32768}})
		s.reread(r, sh, t0.Add(-time.Hour))
		c.between(s)
		next := r
		next.Load, next.When = c.load, t0.Add(time.Minute)
		if _, why := s.reread(next, sh, t0.Add(time.Second+c.started)); why != c.want {
			t.Errorf("%s: %q, want %q", name, why, c.want)
		}
	}
	s := NewStore(4)
	for range 50 {
		s.reread(r, sh, t0)
	}
	if n := len(s.shapes["m"]); n != shapesKept {
		t.Errorf("%d prompts kept", n)
	}
}

func TestRereadThroughProxy(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"type":"message","model":"m","usage":{"input_tokens":12143,"cache_read_input_tokens":22,"output_tokens":5}}`)
	}))
	defer up.Close()
	store := NewStore(4)
	front := proxyFor(t, up.URL, store)
	for _, v := range []string{"502", "06d"} {
		b, _ := json.Marshal(j{"model": "m", "system": "version " + v + ".\n" + text("main", 1600), "messages": []any{j{"role": "user", "content": v}}})
		post(t, front.URL+"/v1/messages", string(b))
	}
	rs := store.Recent(2)
	if len(rs) != 2 || rs[1].Reread != 0 || rs[0].Why != SystemChanged || rs[0].Reread < 11000 {
		t.Errorf("%+v", rs)
	}
}

func FuzzReadShape(f *testing.F) {
	for _, d := range dialects {
		f.Add([]byte(fmt.Sprintf(d.body, d.user+","+d.turn(1, "read", `{"path":"a"}`, "x"))))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		if sh, ok := readShape(b); ok {
			if p, all, why := sh.after(sh); p != sh.size || all != sh.size || why != "" {
				t.Errorf("not the same as itself: %d %d of %d %q", p, all, sh.size, why)
			}
		}
	})
}

func BenchmarkReadShape(b *testing.B) {
	d := dialects["anthropic"]
	var ms []string
	for i := range 100 {
		ms = append(ms, d.turn(i, "read", `{"path":"a"}`, strings.Repeat("some code\n", 100)))
	}
	body := []byte(fmt.Sprintf(d.body, strings.Join(ms, ",")))
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		readShape(body)
	}
}
