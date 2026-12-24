package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// Card is everything one model did.
type Card struct {
	Version int // of the task set
	Model   string
	Server  string
	Ctx     int `json:",omitempty"` // 0 when the server decides
	Each    int // runs per task
	Runs    []Run
	Skipped []string `json:",omitempty"` // tasks that don't fit the context
}

type Totals struct {
	Runs, Pass     int
	Calls, Valid   int
	Edits, Applied int
	Loops          int
	Quit           int // said it was done when it wasn't
}

func (c Card) Totals() Totals {
	var t Totals
	for _, r := range c.Runs {
		t.Runs++
		t.Calls += r.Calls
		t.Valid += r.Valid
		t.Edits += r.Edits
		t.Applied += r.Applied
		if r.Pass {
			t.Pass++
		}
		if r.End == Looped {
			t.Loops++
		}
		if r.End == Done && !r.Pass && r.Calls > 0 {
			t.Quit++
		}
	}
	return t
}

func (c Card) of(id string) (rs []Run) {
	for _, r := range c.Runs {
		if r.Task == id {
			rs = append(rs, r)
		}
	}
	return rs
}

func (c Card) Head() string {
	s := c.Model + "  " + c.Server
	if c.Ctx > 0 {
		s += fmt.Sprintf("  ctx %dk", c.Ctx>>10)
	}
	return s + "  " + count(c.Each, "run") + " a task\n\n"
}

const wide = 36

// Row is one task's line, or "" if the card has nothing on it.
func (c Card) Row(t Task) string {
	if slices.Contains(c.Skipped, t.ID) {
		return fmt.Sprintf("  %-*s skipped, needs a bigger context\n", wide, t.Title)
	}
	rs := c.of(t.ID)
	if len(rs) == 0 {
		return ""
	}
	return fmt.Sprintf("  %-*s %-6s %s\n", wide, t.Title, passed(rs), note(t, rs))
}

func passed(rs []Run) string {
	n := 0
	for _, r := range rs {
		if r.Pass {
			n++
		}
	}
	return fmt.Sprintf("%d/%d", n, len(rs))
}

// note says how long the good runs took, or why the bad ones failed.
func note(t Task, rs []Run) string {
	var turns []int
	why := map[string]int{}
	edits, missed := 0, 0
	for _, r := range rs {
		if r.Pass {
			turns = append(turns, r.Turns)
			continue
		}
		why[reason(t, r)]++
		edits += r.Edits
		missed += r.NoMatch + r.ManyMatch
	}
	if len(why) == 0 {
		slices.Sort(turns)
		return count(turns[len(turns)/2], "turn")
	}
	var top string
	for w, n := range why {
		if n > why[top] || n == why[top] && w < top {
			top = w
		}
	}
	if top == noMatch {
		top += fmt.Sprintf(" (%d of %d)", missed, edits)
	}
	return top
}

const noMatch = "edits didn't match the file"

// reason is the most telling thing about a failed run. Edits that never
// land come before the loop they usually end in.
func reason(t Task, r Run) string {
	switch {
	case r.End == Failed:
		return "server couldn't read its reply: " + short(r.Err, 60)
	case r.Calls == 0 && r.AsText > 0:
		return "wrote its tool calls as text"
	case r.Calls == 0 && r.End == Done:
		return "never called a tool"
	case r.Calls > 0 && r.Valid == 0:
		return "no valid tool calls"
	case t.right && r.Touched:
		return "changed code that was right"
	case r.NoMatch+r.ManyMatch > 0 && r.Applied == 0 && !r.Touched:
		return noMatch
	case r.End == Looped:
		return "kept repeating " + r.LoopOn
	case r.End == Turns:
		return fmt.Sprintf("not done after %d turns", maxTurns)
	case r.End == Full:
		return "ran out of context"
	case r.End == Tokens:
		return "ran out of tokens"
	case r.End == Timeout:
		return "ran out of time"
	case !r.Touched:
		return "stopped without changing anything"
	}
	return "stopped with the tests failing"
}

func (c Card) Foot() string {
	t := c.Totals()
	if t.Runs == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n  tasks       %d/%d\n", t.Pass, t.Runs)
	fmt.Fprintf(&b, "  tool calls  %d/%d valid\n", t.Valid, t.Calls)
	fmt.Fprintf(&b, "  edits       %d/%d applied\n", t.Applied, t.Edits)
	fmt.Fprintf(&b, "  loops       %d/%d runs\n", t.Loops, t.Runs)
	fmt.Fprintf(&b, "  quit early  %d/%d runs\n", t.Quit, t.Runs)
	return b.String()
}

// Compare puts several cards side by side.
func Compare(cards []Card, tasks []Task) string {
	var b strings.Builder
	w := make([]int, len(cards))
	line := func(name string, cell func(Card) string) {
		fmt.Fprintf(&b, "  %-*s", wide, name)
		for i, c := range cards {
			fmt.Fprintf(&b, "  %*s", w[i], cmp.Or(cell(c), "-"))
		}
		b.WriteString("\n")
	}
	for i, c := range cards {
		w[i] = max(7, utf8.RuneCountInString(c.Model))
	}
	line("", func(c Card) string { return c.Model })
	for _, t := range tasks {
		line(t.Title, func(c Card) string {
			if rs := c.of(t.ID); len(rs) > 0 {
				return passed(rs)
			}
			return ""
		})
	}
	b.WriteString("\n")
	for _, x := range []struct {
		name string
		of   func(Totals) (int, int)
	}{
		{"tasks", func(t Totals) (int, int) { return t.Pass, t.Runs }},
		{"valid tool calls", func(t Totals) (int, int) { return t.Valid, t.Calls }},
		{"edits applied", func(t Totals) (int, int) { return t.Applied, t.Edits }},
		{"loops", func(t Totals) (int, int) { return t.Loops, t.Runs }},
		{"quit early", func(t Totals) (int, int) { return t.Quit, t.Runs }},
	} {
		line(x.name, func(c Card) string {
			n, of := x.of(c.Totals())
			return fmt.Sprintf("%d/%d", n, of)
		})
	}
	return b.String()
}

func count(n int, w string) string {
	if n != 1 {
		w += "s"
	}
	return fmt.Sprintf("%d %s", n, w)
}

func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
