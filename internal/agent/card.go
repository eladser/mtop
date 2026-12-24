package agent

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/eladser/mtop/internal/gpu"
)

// Card is everything one model did.
type Card struct {
	Version int // of the task set
	Time    time.Time
	Model   string
	Server  string
	Quant   string        `json:",omitempty"`
	Digest  string        `json:",omitempty"` // of the model, ollama only
	Driver  string        `json:",omitempty"` // of the GPU, nvidia only
	GPU     string        `json:",omitempty"` // empty when the server is another machine
	CPU     int           `json:",omitempty"` // percent of the model that isn't on the GPU
	VRAM    int64         `json:",omitempty"` // bytes the model takes
	Ctx     int           `json:",omitempty"` // 0 when the server doesn't say
	DefCtx  int           `json:",omitempty"` // what the server loads without being asked
	Each    int           // runs per task
	Timeout time.Duration // per run
	Stopped bool          `json:",omitempty"` // before every run was done
	Runs    []Run
	Speeds  []Speed `json:",omitempty"`
	Usage   Usage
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

// Complete is false when the test stopped before the end.
func (c Card) Complete(tasks []Task) bool {
	return !slices.ContainsFunc(tasks, func(t Task) bool {
		return len(c.of(t.ID)) < max(c.Each, 1) && !slices.Contains(c.Skipped, t.ID)
	})
}

// Text is the whole scorecard.
func (c Card) Text(tasks []Task) string {
	var b strings.Builder
	b.WriteString(c.Head())
	for _, t := range tasks {
		b.WriteString(c.Row(t))
	}
	b.WriteString(c.Foot() + c.SpeedTable())
	return b.String()
}

func (c Card) Head() string {
	parts := []string{c.Model}
	if c.Quant != "" {
		parts = append(parts, c.Quant)
	}
	parts = append(parts, c.Server)
	if c.GPU != "" {
		parts = append(parts, c.GPU)
	}
	if c.Ctx > 0 {
		parts = append(parts, "ctx "+kTok(c.Ctx))
	}
	switch {
	case c.CPU > 0:
		parts = append(parts, fmt.Sprintf("%d%% on CPU", c.CPU))
	case c.VRAM > 0:
		parts = append(parts, "all on GPU")
	}
	s := strings.Join(append(parts, count(c.Each, "run")+" a task"), "  ") + "\n"
	if c.DefCtx > 0 && c.DefCtx < c.Ctx {
		s += fmt.Sprintf("on its own this server loads it with ctx %s, so set num_ctx to get these results\n", kTok(c.DefCtx))
	}
	return s + "\n"
}

func kTok(n int) string { return fmt.Sprintf("%dk", n>>10) }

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
		return "kept repeating " + short(r.LoopOn, 40)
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
	if u := c.Usage; u.Total > 0 {
		fmt.Fprintf(&b, "  gpu         peak %.1f of %.0f GB", float64(u.Peak)/1024, float64(u.Total)/1024)
		if u.Joules > 0 && t.Pass > 0 {
			fmt.Fprintf(&b, ", %.2g Wh per finished task", u.Joules/3600/float64(t.Pass))
		}
		if s := throttled(u.Throttle); s != "" {
			b.WriteString(", slowed down by " + s)
		}
		b.WriteString("\n")
	}
	if v, why := c.Verdict(); v != "" {
		fmt.Fprintf(&b, "\n  verdict     %s\n", v)
		if why != "" {
			fmt.Fprintf(&b, "              %s\n", why)
		}
	}
	return b.String()
}

func throttled(bits uint8) string {
	switch {
	case bits&gpu.ThrottleThermal != 0:
		return "heat"
	case bits&gpu.ThrottlePower != 0:
		return "the power supply"
	case bits != 0:
		return "the hardware"
	}
	return ""
}

func (c Card) SpeedTable() string {
	if len(c.Speeds) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n  %-6s %14s %14s %12s\n", "ctx", "prefill", "decode", "first token")
	for _, s := range c.Speeds {
		fmt.Fprintf(&b, "  %-6s %14s %14s %11.1fs\n", kTok(s.Ctx), tokS(s.Prefill), tokS(s.Decode), s.First.Seconds())
	}
	return b.String()
}

func tokS(f float64) string {
	if f <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f tok/s", f)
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

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s)
}

// short also drops escape codes, since s can be whatever a model made up.
func short(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = printable(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
