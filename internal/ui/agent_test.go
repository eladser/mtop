package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/eladser/mtop/internal/proxy"
	"github.com/eladser/mtop/internal/sources"
)

func TestAgentHealth(t *testing.T) {
	t.Setenv("MTOP_GPU", "apple")
	now := demoBase
	store := proxy.NewStore(8)
	var notes []string
	a := New(nil, nil, store, "", "test", 0, func(s string) { notes = append(notes, s) }, 93, 87, false)
	a.now, a.start, a.w, a.h = func() time.Time { return now }, demoBase, 120, 40
	a.SetTarget("127.0.0.1:11434")
	rows := []sources.Row{
		{Name: "a:latest", From: "ollama", Base: "127.0.0.1:11434"},
		{Name: "b", From: "ollama", Base: "127.0.0.1:11434"},
	}
	poll := func(d time.Duration) string {
		now = now.Add(d)
		a.Update(data{rows: rows, alive: []string{"ollama"}})
		return a.verdictLine(60)
	}
	turn := func(model string, tn proxy.Turn) { store.AddTurn(model, tn, now) }

	free := func() int { return a.reqRows() }
	poll(0)
	before := free()
	turn("a", proxy.Turn{Calls: 299})
	turn("a:latest", proxy.Turn{Calls: 1, Bad: 1})
	if v := poll(time.Second); v != "" || a.agentLine(60) != "  tools 99% valid" {
		t.Errorf("%q, %q", v, a.agentLine(60))
	}
	if free() != before-1 {
		t.Errorf("%d request rows with the line and %d without", free(), before)
	}

	turn("a", proxy.Turn{Calls: 1, Loop: "edit\x1b[31m", Times: 3, NewLoop: true})
	if v := poll(time.Second); v != "  ↳ agent repeating edit[31m, 3x" {
		t.Errorf("%q", v)
	}
	turn("a", proxy.Turn{Calls: 1, Loop: "edit", Times: 4})
	poll(time.Second)
	if len(notes) != 1 || strings.ContainsRune(notes[0], 0x1b) || !strings.HasPrefix(notes[0], "agent on a keeps repeating edit") {
		t.Errorf("notified %q", notes)
	}
	if a.sel = 1; a.agentLine(60) != "" || a.verdictLine(60) != "" {
		t.Error("the other model got it too")
	}
	a.sel = 0

	// out of it, then in again right away and once more later
	turn("a", proxy.Turn{Calls: 1})
	if v := poll(time.Second); v != "" || a.agentLine(60) != "  tools 99% valid · 1 loop" {
		t.Errorf("%q, %q", v, a.agentLine(60))
	}
	turn("a", proxy.Turn{Calls: 1, Loop: "edit", Times: 3, NewLoop: true})
	poll(time.Second)
	if len(notes) != 1 || !strings.HasSuffix(a.agentLine(60), "2 loops") {
		t.Errorf("%q, %q", notes, a.agentLine(60))
	}
	now = now.Add(2 * time.Minute)
	turn("a", proxy.Turn{Calls: 1, Loop: "edit", Times: 3, NewLoop: true})
	if poll(time.Second); len(notes) != 2 {
		t.Errorf("notified %q", notes)
	}
	// an agent that gave up isn't looping forever
	if v := poll(6 * time.Minute); v != "" {
		t.Errorf("%q", v)
	}
}

func TestDemoLoop(t *testing.T) {
	t.Setenv("MTOP_GPU", "apple")
	for _, tt := range []struct {
		at   time.Duration
		want string
	}{{9 * time.Second, ""}, {12500 * time.Millisecond, "↳ agent repeating edit_file, 4x"}, {15 * time.Second, ""}} {
		a := demoAt(t, tt.at, 80, 24, 1)
		got := stripANSI(a.View().Content)
		if has := strings.Contains(got, "agent repeating"); has != (tt.want != "") || !strings.Contains(got, tt.want) {
			t.Errorf("t=%v want %q\n%s", tt.at, tt.want, got)
		}
		if w := widest(got); w > 80 {
			t.Errorf("a line is %d wide at 80 cols", w)
		}
	}
}
