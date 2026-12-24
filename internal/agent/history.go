package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
)

// Save writes the card to its own file in dir.
func (c Card) Save(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, c.Model)
	if r := []rune(name); len(r) > 100 { // a llama.cpp name can be a whole path
		name = string(r[len(r)-100:])
	}
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, c.Time.UTC().Format("20060102-150405.000-")+name+".json"), b, 0o600)
}

// Saved is every card of a model in dir, oldest first. Files that can't be
// read are left out and named in the error.
func Saved(dir, model string) ([]Card, error) {
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	var out []Card
	var errs []error
	for _, e := range files {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		f := filepath.Join(dir, e.Name())
		var c Card
		b, err := os.ReadFile(f)
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", f, err))
			continue
		}
		if SameModel(c.Model, model) {
			out = append(out, c)
		}
	}
	slices.SortStableFunc(out, func(a, b Card) int { return a.Time.Compare(b.Time) })
	return out, errors.Join(errs...)
}

// SameModel goes by what Ollama takes as the same name.
func SameModel(a, b string) bool {
	clean := func(s string) string {
		return strings.TrimSuffix(strings.TrimPrefix(strings.ToLower(s), "library/"), ":latest")
	}
	return clean(a) == clean(b)
}

// Previous is the newest card before the last one that ran the same tasks.
func Previous(cards []Card) (Card, bool) {
	if len(cards) == 0 {
		return Card{}, false
	}
	last := cards[len(cards)-1]
	for _, c := range slices.Backward(cards[:len(cards)-1]) {
		if c.Version == last.Version && slices.Equal(c.asked(), last.asked()) {
			return c, true
		}
	}
	return Card{}, false
}

func (c Card) asked() []string {
	ids := slices.Clone(c.Skipped)
	for _, r := range c.Runs {
		ids = append(ids, r.Task)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// Change says what's different between two cards of a model. Only counts of
// whole runs get a judgement. Edits and calls come in bursts within a run,
// so the same math would see changes that aren't there.
func Change(old, now Card) string {
	var b strings.Builder
	const day = "2 Jan 2006 15:04"
	fmt.Fprintf(&b, "  since %s\n\n", old.Time.Local().Format(day))
	same := true
	for _, x := range [][3]string{
		{"server", old.Server, now.Server},
		{"driver", old.Driver, now.Driver},
		{"gpu", old.GPU, now.GPU},
		{"quant", old.Quant, now.Quant},
		{"model file", short(old.Digest, 13), short(now.Digest, 13)},
		{"context", kTok(old.Ctx), kTok(now.Ctx)},
		{"time per run", old.Timeout.String(), now.Timeout.String()},
		{"on CPU", fmt.Sprintf("%d%%", old.CPU), fmt.Sprintf("%d%%", now.CPU)},
	} {
		if x[1] != x[2] {
			same = false
			fmt.Fprintf(&b, "  %-18s%s -> %s\n", x[0], orDash(x[1]), orDash(x[2]))
		}
	}
	if same {
		b.WriteString("  same setup\n")
	}

	// a smaller context can skip a task the other card has
	both := func(a, b Card) Totals {
		a.Runs = slices.DeleteFunc(slices.Clone(a.Runs), func(r Run) bool { return len(b.of(r.Task)) == 0 })
		return a.Totals()
	}
	o, n := both(old, now), both(now, old)
	b.WriteString("\n")
	line := func(name string, a, an, z, zn int, judged string) {
		b.WriteString(strings.TrimRight(fmt.Sprintf("  %-18s%-20s%s", name, fmt.Sprintf("%d/%d -> %d/%d", a, an, z, zn), judged), " ") + "\n")
	}
	line("tasks", o.Pass, o.Runs, n.Pass, n.Runs, judge(o.Pass, o.Runs, n.Pass, n.Runs, true))
	line("loops", o.Loops, o.Runs, n.Loops, n.Runs, judge(o.Loops, o.Runs, n.Loops, n.Runs, false))
	line("quit early", o.Quit, o.Runs, n.Quit, n.Runs, judge(o.Quit, o.Runs, n.Quit, n.Runs, false))
	line("valid tool calls", o.Valid, o.Calls, n.Valid, n.Calls, "")
	line("edits applied", o.Applied, o.Edits, n.Applied, n.Edits, "")
	for _, s := range slices.Backward(now.Speeds) {
		i := slices.IndexFunc(old.Speeds, func(x Speed) bool { return x.Ctx == s.Ctx })
		if i >= 0 {
			fmt.Fprintf(&b, "  %-18s%s -> %s\n", "decode at "+kTok(s.Ctx), tokS(old.Speeds[i].Decode), tokS(s.Decode))
			break
		}
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// judge calls a change only when the ranges the two rates could really be
// in don't touch.
func judge(a, an, z, zn int, moreIsBetter bool) string {
	alo, ahi := wilson(a, an)
	zlo, zhi := wilson(z, zn)
	switch {
	case zlo > ahi && moreIsBetter, zhi < alo && !moreIsBetter:
		return "better"
	case zlo > ahi, zhi < alo:
		return "worse"
	}
	return "no clear change"
}

// wilson is the 95% score interval for k out of n.
func wilson(k, n int) (lo, hi float64) {
	if n == 0 {
		return 0, 1
	}
	const z = 1.96
	p, m := float64(k)/float64(n), float64(n)
	mid := p + z*z/(2*m)
	d := z * math.Sqrt(p*(1-p)/m+z*z/(4*m*m))
	return (mid - d) / (1 + z*z/m), (mid + d) / (1 + z*z/m)
}
