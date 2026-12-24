package agent

import (
	"fmt"
	"slices"
)

// bigger are the tasks that go through several files or need more than one
// thing right at once. The rest are small fixes.
var bigger = []string{"02-parameter", "03-rename", "11-side-effects", "12-undo", "13-merge-copies", "14-old-docs"}

// Set from seven models on a 5090, 2026-12-24. They got 100, 100, 88, 79,
// 71, 8 and 0% on small fixes, 100, 72, 72, 22, 11, 0 and 0% on bigger jobs.
const (
	good = 80 // percent of runs
	fair = 50
)

// Verdict says in words what the counts mean, by fixed rules. It's empty
// unless every task that fits the context ran in full.
func (c Card) Verdict() (verdict, why string) {
	if !c.Complete(Tasks()) {
		return "", ""
	}
	if c.Each < DefRuns {
		return fmt.Sprintf("needs %d runs a task", DefRuns), ""
	}
	pass, runs := c.split()
	if runs[0] == 0 || runs[1] == 0 {
		return "", ""
	}
	grade := func(i int) string {
		switch p := 100 * pass[i] / runs[i]; {
		case p >= good:
			return "good for"
		case p >= fair:
			return "hit and miss on"
		}
		return "not good for"
	}
	switch small, big := grade(0), grade(1); {
	case small != big:
		verdict = small + " small fixes, " + big + " bigger jobs"
	case small == "not good for":
		verdict = "not usable as a coding agent"
	default:
		verdict = small + " small fixes and bigger jobs"
	}
	if n := len(c.Skipped); n > 0 {
		verdict += fmt.Sprintf(" (%s didn't fit the context)", count(n, "task"))
	}
	return verdict, c.cause()
}

// split counts small fixes and bigger jobs apart, in that order.
func (c Card) split() (pass, runs [2]int) {
	for _, r := range c.Runs {
		i := 0
		if slices.Contains(bigger, r.Task) {
			i = 1
		}
		runs[i]++
		if r.Pass {
			pass[i]++
		}
	}
	return pass, runs
}

// cause is what most of the failed runs have in common, if anything.
func (c Card) cause() string {
	right := ""
	for _, t := range Tasks() {
		if t.right {
			right = t.ID
		}
	}
	var fails, text, idle, garbled, edits, missed, missRuns, loops, limits, slow, broke, quit int
	for _, r := range c.Runs {
		if r.Pass {
			continue
		}
		fails++
		edits += r.Edits
		if n := r.NoMatch + r.ManyMatch; n > 0 {
			missed += n
			missRuns++
		}
		switch {
		case r.End == Failed:
			garbled++
		case r.Calls == 0 && r.AsText > 0:
			text++
		case r.Calls == 0 && r.End == Done:
			idle++
		case r.End == Looped:
			loops++
		case r.End == Timeout:
			slow++
		case r.End == Turns || r.End == Tokens || r.End == Full:
			limits++
		case r.Task == right && r.Touched:
			broke++
		case r.End == Done:
			quit++
		}
	}
	of := func(n int) string { return fmt.Sprintf("%d of %d failed runs", n, fails) }
	switch half := (fails + 1) / 2; {
	case fails == 0:
		return ""
	case garbled >= half:
		return of(garbled) + " wrote a reply the server couldn't read, often a chat template problem"
	case text >= half:
		return of(text) + " wrote tool calls as text, often a chat template problem"
	case idle >= half:
		return of(idle) + " never called a tool"
	case missRuns >= half && 2*missed >= edits:
		return fmt.Sprintf("%d of %d edits in failed runs didn't match the file", missed, edits)
	case loops >= half:
		return of(loops) + " got stuck repeating a call"
	case slow >= half && c.CPU > 0:
		return fmt.Sprintf("%s ran out of time, with %d%% of the model on CPU", of(slow), c.CPU)
	case slow >= half:
		return of(slow) + " ran out of time, -timeout gives them more"
	case limits+slow >= half:
		return of(limits+slow) + " hit a limit before finishing"
	case broke >= half:
		return of(broke) + " changed code that was already right"
	case quit >= half:
		return of(quit) + " said it was done when it wasn't"
	}
	return ""
}
