package agent

import (
	"fmt"
	"html"
	"slices"
	"strings"
	"unicode/utf8"
)

// setups is what the numbers were measured on, one line if it's the same
// for every card.
func setups(cards []Card) []string {
	var each []string
	for _, c := range cards {
		parts := []string{c.Server}
		if c.GPU != "" {
			parts = append(parts, c.GPU)
		}
		if c.Ctx > 0 {
			parts = append(parts, "ctx "+kTok(c.Ctx))
		}
		if c.CPU > 0 {
			parts = append(parts, fmt.Sprintf("%d%% on CPU", c.CPU))
		}
		parts = append(parts, count(c.Each, "run")+" a task")
		if c.Stopped {
			parts = append(parts, "stopped early")
		}
		if n, all := len(c.asked())-len(c.Skipped), len(Tasks()); n < all {
			parts = append(parts, fmt.Sprintf("%d of %d tasks", n, all))
		}
		each = append(each, printable(strings.Join(append(parts, fmt.Sprintf("task set %d", c.Version)), ", ")))
	}
	if len(slices.Compact(slices.Clone(each))) == 1 {
		return each[:1]
	}
	for i, c := range cards {
		each[i] = printable(c.Model) + ": " + each[i]
	}
	return each
}

func ratio(n, of int) string {
	if of == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", n, of)
}

func (c Card) decode() string {
	if len(c.Speeds) == 0 {
		return "-"
	}
	s := c.Speeds[len(c.Speeds)-1]
	return tokS(s.Decode) + " at " + kTok(s.Ctx)
}

// Markdown is a table for GitHub or Reddit.
func Markdown(cards []Card) string {
	var b strings.Builder
	row := func(cells ...string) {
		for _, c := range cells {
			b.WriteString("| " + strings.ReplaceAll(orDash(printable(c)), "|", `\|`) + " ")
		}
		b.WriteString("|\n")
	}
	row("Model", "Quant", "Small fixes", "Bigger jobs", "Total", "Edits applied", "Loops", "Decode", "Verdict")
	b.WriteString(strings.Repeat("|---", 9) + "|\n")
	for _, c := range cards {
		t := c.Totals()
		pass, runs := c.split()
		v, _ := c.Verdict()
		row(c.Model, c.Quant, ratio(pass[0], runs[0]), ratio(pass[1], runs[1]), ratio(t.Pass, t.Runs),
			ratio(t.Applied, t.Edits), ratio(t.Loops, t.Runs), c.decode(), v)
	}
	b.WriteString("\n")
	for i, s := range setups(cards) {
		if i > 0 {
			b.WriteString("  \n")
		}
		b.WriteString(s)
	}
	b.WriteString(". Measured with [mtop](https://github.com/eladser/mtop) agent.\n")
	return b.String()
}

const (
	bgCol   = "#0D1117"
	inkCol  = "#E6EDF3"
	dimCol  = "#9198A1"
	lineCol = "#2A313C"
	passCol = "#4ECDC4" // the accent in the TUI
	missCol = "#6E7681"
)

// SVG draws the cards as a grid, a dot for every run: filled if it passed,
// hollow if it didn't.
func SVG(cards []Card, tasks []Task) string {
	const (
		pad, rowH = 32, 26
		ch        = 7.9 // width of a 13px monospace character, rounded up
	)
	var b strings.Builder
	text := func(x, y float64, size int, fill, anchor, s string) {
		fmt.Fprintf(&b, `<text x="%.1f" y="%.1f" font-size="%d" fill="%s" text-anchor="%s">%s</text>`+"\n", x, y, size, fill, anchor, html.EscapeString(printable(s)))
	}
	tasks = slices.DeleteFunc(slices.Clone(tasks), func(t Task) bool {
		return !slices.ContainsFunc(cards, func(c Card) bool { return slices.Contains(c.asked(), t.ID) })
	})

	colW := make([]float64, len(cards))
	labelW := wide * ch
	w := pad + labelW
	runs := 1
	for _, c := range cards {
		runs = max(runs, c.Each)
	}
	for i, c := range cards {
		n := max(utf8.RuneCountInString(c.Model), utf8.RuneCountInString(c.Quant), len(c.decode()))
		colW[i] = max(float64(n)*ch, float64(min(runs, 10))*16) + 24
		w += colW[i]
	}
	// verdicts line up after the names, one card alone has its name on top
	names := 0
	for _, c := range cards {
		if len(cards) > 1 {
			names = max(names, utf8.RuneCountInString(c.Model)+3)
		}
	}
	foot := append([]string{"each dot is a run, filled if it passed"}, setups(cards)...)
	foot = append(foot, "github.com/eladser/mtop")
	for _, s := range foot {
		w = max(w, pad+float64(utf8.RuneCountInString(s))*ch)
	}
	for _, c := range cards {
		v, why := c.Verdict()
		w = max(w, pad+float64(names+max(len(v), len(why)))*ch)
	}
	w += pad

	y := float64(pad + 14)
	text(pad, y, 16, passCol, "start", "mtop agent")
	x := pad + labelW
	for i, c := range cards {
		text(x+colW[i]/2, y, 13, inkCol, "middle", c.Model)
		text(x+colW[i]/2, y+18, 12, dimCol, "middle", c.Quant)
		x += colW[i]
	}
	y += 32
	rule := func() {
		fmt.Fprintf(&b, `<path d="M%d %.1fH%.1f" stroke="%s"/>`+"\n", pad, y, w-pad, lineCol)
	}
	rule()
	for _, t := range tasks {
		y += rowH
		text(pad, y-4, 13, inkCol, "start", t.Title)
		x := pad + labelW
		for i, c := range cards {
			mid := x + colW[i]/2
			x += colW[i]
			rs := c.of(t.ID)
			switch {
			case len(rs) == 0:
				text(mid, y-4, 13, dimCol, "middle", "-")
			case len(rs) > 10:
				text(mid, y-4, 13, inkCol, "middle", passed(rs))
			default:
				// passes first, the order of the runs says nothing
				slices.SortStableFunc(rs, func(a, b Run) int {
					if a.Pass == b.Pass {
						return 0
					}
					if a.Pass {
						return -1
					}
					return 1
				})
				for j, r := range rs {
					cx := mid + (float64(j)-float64(len(rs)-1)/2)*16
					if r.Pass {
						fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="5" fill="%s"/>`+"\n", cx, y-8, passCol)
					} else {
						fmt.Fprintf(&b, `<circle cx="%.1f" cy="%.1f" r="4.25" fill="none" stroke="%s" stroke-width="1.5"/>`+"\n", cx, y-8, missCol)
					}
				}
			}
		}
	}
	y += 12
	rule()
	for _, l := range []struct {
		name string
		of   func(Card) string
	}{
		{"tasks finished", func(c Card) string { t := c.Totals(); return ratio(t.Pass, t.Runs) }},
		{"edits applied", func(c Card) string { t := c.Totals(); return ratio(t.Applied, t.Edits) }},
		{"decode", Card.decode},
	} {
		y += rowH
		text(pad, y-4, 13, dimCol, "start", l.name)
		x := pad + labelW
		for i, c := range cards {
			text(x+colW[i]/2, y-4, 13, inkCol, "middle", l.of(c))
			x += colW[i]
		}
	}
	y += 12
	rule()
	for _, c := range cards {
		v, why := c.Verdict()
		if v == "" {
			continue
		}
		y += 24
		if names > 0 {
			text(pad, y, 13, inkCol, "start", c.Model)
		}
		text(pad+float64(names)*ch, y, 13, inkCol, "start", v)
		if why != "" {
			y += 17
			text(pad+float64(names)*ch, y, 12, dimCol, "start", why)
		}
	}
	y += 12
	for _, s := range foot {
		y += 20
		text(pad, y, 12, dimCol, "start", s)
	}
	h := y + pad - 8
	return fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="%.0f" height="%.0f" viewBox="0 0 %.0f %.0f" font-family="ui-monospace, SFMono-Regular, Menlo, Consolas, 'DejaVu Sans Mono', monospace" xml:space="preserve">
<rect width="100%%" height="100%%" rx="8" fill="%s"/>
%s</svg>
`, w, h, w, h, bgCol, b.String())
}
