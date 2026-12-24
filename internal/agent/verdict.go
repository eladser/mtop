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
// unless every task ran.
func (c Card) Verdict() (verdict, why string) {
	if n := len(c.Skipped); n > 0 {
		return fmt.Sprintf("none, the context is too small for %s", count(n, "task")), ""
	}
	for _, t := range Tasks() {
		if len(c.of(t.ID)) == 0 {
			return "", ""
		}
	}
	var pass, runs [2]int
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
	small, big := 100*pass[0]/runs[0], 100*pass[1]/runs[1]
	switch {
	case small >= good && big >= good:
		verdict = "good for small fixes and bigger jobs"
	case small >= good && big >= fair:
		verdict = "good for small fixes, hit and miss on bigger jobs"
	case small >= good:
		verdict = "good for small fixes, not for bigger jobs"
	case small >= fair:
		verdict = "hit and miss, even on small fixes"
	default:
		verdict = "not usable as a coding agent"
	}
	return verdict, c.cause()
}

// cause is what most of the failed runs have in common, if anything.
func (c Card) cause() string {
	var fails, text, idle, edits, missed, loops, limits, slow, quit int
	for _, r := range c.Runs {
		if r.Pass {
			continue
		}
		fails++
		edits += r.Edits
		missed += r.NoMatch + r.ManyMatch
		switch {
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
		case r.End == Done:
			quit++
		}
	}
	of := func(n int) string { return fmt.Sprintf("%d of %d failed runs", n, fails) }
	switch half := (fails + 1) / 2; {
	case fails == 0:
		return ""
	case text >= half:
		return of(text) + " wrote tool calls as text, often a chat template problem"
	case idle >= half:
		return of(idle) + " never called a tool"
	case missed >= half && 2*missed >= edits:
		return fmt.Sprintf("%d of %d edits in failed runs didn't match the file", missed, edits)
	case loops >= half:
		return of(loops) + " got stuck repeating a call"
	case slow >= half && c.CPU > 0:
		return fmt.Sprintf("%s ran out of time, with %d%% of the model on CPU", of(slow), c.CPU)
	case slow >= half:
		return of(slow) + " ran out of time, -timeout gives them more"
	case limits+slow >= half:
		return of(limits+slow) + " hit a limit before finishing"
	case quit >= half:
		return of(quit) + " said it was done when it wasn't"
	}
	return ""
}
