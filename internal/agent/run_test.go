package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eladser/mtop/internal/chat"
)

type script func(t Task, turn int, last string) chat.Msg

// fake is a model that follows a script. It knows the task from the prompt,
// like a real one would.
func fake(s script) Model {
	return Model{Name: "fake", Timeout: time.Minute, Chat: func(_ context.Context, _ chat.Opts, ms []chat.Msg, _ []chat.Tool) (chat.Reply, error) {
		i := slices.IndexFunc(Tasks(), func(t Task) bool { return t.Prompt == ms[1].Content })
		turn := 0
		for _, m := range ms {
			if m.Role == "assistant" {
				turn++
			}
		}
		m := s(Tasks()[i], turn, ms[len(ms)-1].Content)
		m.Role = "assistant"
		return chat.Reply{Msg: m, OutTk: 10}, nil
	}}
}

func call(name string, kv ...string) chat.Call {
	a := map[string]string{}
	for i := 0; i < len(kv); i += 2 {
		a[kv[i]] = kv[i+1]
	}
	b, _ := json.Marshal(a)
	return chat.Call{ID: "c", Name: name, Args: string(b)}
}

func does(c ...chat.Call) chat.Msg { return chat.Msg{Calls: c} }
func says(s string) chat.Msg       { return chat.Msg{Content: s} }

func play(t *testing.T, m Model) Card {
	t.Helper()
	c := Card{Version: Version, Model: m.Name, Server: "test", Each: 3}
	for _, task := range Tasks() {
		for i := range 3 {
			r, err := m.Try(context.Background(), task, i+1)
			if err != nil {
				t.Fatal(err)
			}
			c.Runs = append(c.Runs, r)
		}
	}
	return c
}

func perfect(t Task, turn int, _ string) chat.Msg {
	fix := t.answers["fix"]
	switch turn {
	case 0:
		return does(call("list_files"))
	case 1:
		var cs []chat.Call
		for _, f := range slices.Sorted(maps.Keys(t.Files)) {
			cs = append(cs, call("read_file", "path", f))
		}
		return does(cs...)
	case 2:
		var cs []chat.Call
		for _, f := range slices.Sorted(maps.Keys(fix)) {
			if t.Files[f] == "" {
				cs = append(cs, call("write_file", "path", f, "content", fix[f]))
				continue
			}
			cs = append(cs, call("edit_file", "path", f, "old_text", t.Files[f], "new_text", fix[f]))
		}
		return does(append(cs, call("run_tests"))...)
	}
	return says("Done.")
}

func TestPerfectModel(t *testing.T) {
	t.Parallel()
	c := play(t, fake(perfect))
	got := c.Totals()
	if got.Pass != 42 || got.Runs != 42 || got.Valid != got.Calls || got.Applied != got.Edits || got.Loops+got.Quit != 0 {
		t.Fatalf("%+v", got)
	}
}

// Every way of being useless scores 0, the already-right task included,
// and says why.
func TestBrokenModels(t *testing.T) {
	for _, c := range []struct {
		name, want string
		s          script
	}{
		{"only talks", "never called a tool", func(Task, int, string) chat.Msg { return says("Looks good to me!") }},
		{"calls as text", "wrote its tool calls as text", func(Task, int, string) chat.Msg {
			return says(`{"name": "read_file", "arguments": {"path": "cart.js"}}`)
		}},
		{"bad json", "no valid tool calls", func(Task, int, string) chat.Msg {
			return does(chat.Call{Name: "read_file", Args: `{"path": "cart.js`})
		}},
		{"unknown tool", "no valid tool calls", func(Task, int, string) chat.Msg { return does(call("bash", "cmd", "ls")) }},
		{"wrong argument", "no valid tool calls", func(Task, int, string) chat.Msg {
			return does(chat.Call{Name: "read_file", Args: `{"path": ["cart.js"]}`})
		}},
		{"edits miss", "edits didn't match the file (9 of 9)", func(t Task, _ int, _ string) chat.Msg {
			f := slices.Sorted(maps.Keys(t.Files))[0]
			return does(call("edit_file", "path", f, "old_text", "nope", "new_text", "x"))
		}},
		{"lists forever", "kept repeating list_files", func(Task, int, string) chat.Msg { return does(call("list_files")) }},
		{"wrecks it", "", func(t Task, turn int, _ string) chat.Msg {
			if turn > 1 {
				return says("Fixed.")
			}
			var cs []chat.Call
			for f := range t.Files {
				cs = append(cs, call("read_file", "path", f), call("write_file", "path", f, "content", "module.exports = {};"))
			}
			return does(cs...)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			card := play(t, fake(c.s))
			if got := card.Totals().Pass; got != 0 {
				t.Errorf("passed %d", got)
			}
			for _, task := range Tasks() {
				if row := card.Row(task); !strings.Contains(row, "0/3") || !strings.Contains(row, c.want) {
					t.Errorf("row %q, want %q", row, c.want)
				}
			}
		})
	}
}

func TestStops(t *testing.T) {
	task := Tasks()[0]
	try := func(m Model) Run {
		t.Helper()
		r, err := m.Try(context.Background(), task, 1)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	busy := fake(func(_ Task, turn int, _ string) chat.Msg {
		return does(call("write_file", "path", "x.js", "content", fmt.Sprint(turn)))
	})
	if r := try(busy); r.End != Turns || r.Turns != maxTurns {
		t.Errorf("busy: %s after %d", r.End, r.Turns)
	}

	inner := busy.Chat
	wordy := busy
	wordy.Chat = func(ctx context.Context, o chat.Opts, ms []chat.Msg, ts []chat.Tool) (chat.Reply, error) {
		rep, err := inner(ctx, o, ms, ts)
		rep.OutTk = o.MaxTok
		return rep, err
	}
	if r := try(wordy); r.End != Tokens || r.OutTk != maxTk {
		t.Errorf("wordy: %s at %d", r.End, r.OutTk)
	}

	slow := Model{Timeout: 20 * time.Millisecond, Chat: func(ctx context.Context, _ chat.Opts, _ []chat.Msg, _ []chat.Tool) (chat.Reply, error) {
		<-ctx.Done()
		return chat.Reply{}, ctx.Err()
	}}
	if r := try(slow); r.End != Timeout {
		t.Errorf("slow: %s", r.End)
	}

	// a reply the server chokes on is the model's fault, a server in
	// trouble isn't
	fails := func(err error) Model {
		return Model{Timeout: time.Minute, Chat: func(context.Context, chat.Opts, []chat.Msg, []chat.Tool) (chat.Reply, error) {
			return chat.Reply{}, err
		}}
	}
	if r := try(fails(errors.New("error parsing tool call"))); r.End != Failed || reason(task, r) != "server couldn't read its reply: error parsing tool call" {
		t.Errorf("choked: %+v", r)
	}
	for _, e := range []error{
		&url.Error{Op: "Post", Err: errors.New("refused")}, io.ErrUnexpectedEOF,
		errors.New("model runner has unexpectedly stopped"), errors.New("server busy, please try again"),
		errors.New("the request exceeds the available context size"),
	} {
		if _, err := fails(e).Try(context.Background(), task, 1); err == nil {
			t.Errorf("%v gave a score", e)
		}
	}

	// the reply limit shrinks with the room left, then the run ends
	var limits []int
	small := busy
	small.Ctx = 8 << 10
	small.Chat = func(ctx context.Context, o chat.Opts, ms []chat.Msg, ts []chat.Tool) (chat.Reply, error) {
		limits = append(limits, o.MaxTok)
		rep, err := inner(ctx, o, ms, ts)
		rep.PromptTk = 2000 * len(limits)
		return rep, err
	}
	if r := try(small); r.End != Full || len(limits) != 4 || !slices.IsSortedFunc(limits, func(a, b int) int { return b - a }) || limits[3] > 2200 {
		t.Errorf("small: %s, limits %v", r.End, limits)
	}

	// knowing the answer without reading first is fine
	quick := fake(func(t Task, turn int, _ string) chat.Msg {
		if turn > 0 {
			return says("Done.")
		}
		return does(call("write_file", "path", "cart.js", "content", t.answers["fix"]["cart.js"]))
	})
	if r := try(quick); !r.Pass {
		t.Errorf("quick: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := busy.Try(ctx, task, 1); err == nil {
		t.Error("a cancelled run gave a score")
	}
}

func TestRepeats(t *testing.T) {
	for s, want := range map[string]bool{
		"": false, "aa": false, "aaa": true, "baaa": true, "aaab": false,
		"abab": false, "ababab": true, "xababab": true, "abcabc": false, "aabaab": false,
	} {
		if Repeats(strings.Split(s, "")) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestTools(t *testing.T) {
	sp := newSpace(Task{Files: map[string]string{"lib/a.js": "one two one"}})
	var r Run
	for _, c := range []struct {
		c    chat.Call
		want string
	}{
		{chat.Call{Name: "list_files"}, "lib/a.js"},
		{call("read_file", "path", "./lib/a.js"), "one two one"},
		{call("read_file", "path", "/lib\\a.js"), "one two one"},
		{call("read_file", "path", "../../etc/passwd"), `error: there is no file "../../etc/passwd"`},
		{call("read_file"), "error: read_file needs path"},
		{call("edit_file", "path", "lib/a.js", "old_text", "one", "new_text", "1"), "error: old_text appears 2 times in lib/a.js. Include more of the lines around it."},
		{call("edit_file", "path", "lib/a.js", "old_text", "", "new_text", "1"), "error: old_text isn't in lib/a.js. It has to match the file exactly."},
		{call("edit_file", "path", "b.js", "old_text", "one", "new_text", "1"), `error: there is no file "b.js"`},
		{call("edit_file", "path", "lib/a.js", "old_text", "two", "new_text", "two"), "error: old_text and new_text are the same"},
		{call("edit_file", "path", "lib/a.js", "old_text", "two", "new_text", "2"), "edited lib/a.js"},
		{call("write_file", "path", "", "content", "x"), "error: path is empty"},
	} {
		if got, err := sp.do(c.c, &r); err != nil || got != c.want {
			t.Errorf("%s %s: %q, %v", c.c.Name, c.c.Args, got, err)
		}
	}
	if sp.files["lib/a.js"] != "one 2 one" || len(sp.files) != 1 {
		t.Errorf("files: %q", sp.files)
	}
	if r.Calls != 11 || r.Valid != 10 || r.Edits != 5 || r.Applied != 1 || r.ManyMatch != 1 || r.NoMatch != 1 || r.NoFile != 1 || r.NoChange != 1 {
		t.Errorf("%+v", r)
	}
}

func TestFits(t *testing.T) {
	for ctx, want := range map[int]int{0: 14, 4 << 10: 0, 8 << 10: 13, DefCtx: 14} {
		n := 0
		for _, task := range Tasks() {
			if (Model{Ctx: ctx}).Fits(task) {
				n++
			}
		}
		if n != want {
			t.Errorf("ctx %d: %d tasks fit, want %d", ctx, n, want)
		}
	}
}
