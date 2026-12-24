// Package agent gives a model small coding jobs with tools and checks the
// result by running the code. Backs the `mtop agent` subcommand.
package agent

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
)

// Version goes up whenever a task, a tool or the system prompt changes.
// Scores from different versions don't compare.
const Version = 1

//go:embed tasks/*.txt
var taskFS embed.FS

// Task is one job. In its file, the first line is the title, then comes
// the prompt, then the project's files, each under a "-- name --" line.
// "test" is the hidden test. "fix/...", "fix2/..." and "wrongN/..." are
// answers the test has to accept and refuse; only our own tests look at those.
type Task struct {
	ID      string
	Title   string
	Prompt  string
	Files   map[string]string
	Test    string
	answers map[string]map[string]string
	right   bool // nothing to fix, the job is to notice
}

func Tasks() []Task {
	names, _ := fs.Glob(taskFS, "tasks/*.txt")
	var out []Task
	for _, n := range names {
		b, _ := taskFS.ReadFile(n)
		out = append(out, parseTask(strings.TrimSuffix(path.Base(n), ".txt"), string(b)))
	}
	return out
}

func parseTask(id, s string) Task {
	t := Task{ID: id, Files: map[string]string{}, answers: map[string]map[string]string{}}
	var name string
	var cur strings.Builder
	flush := func() {
		body := cur.String()
		cur.Reset()
		dir, rest, _ := strings.Cut(name, "/")
		switch {
		case name == "":
			title, prompt, _ := strings.Cut(body, "\n")
			t.Title, t.Prompt = title, strings.TrimSpace(prompt)
		case name == "test":
			t.Test = body
		case strings.HasPrefix(dir, "fix") || strings.HasPrefix(dir, "wrong"):
			if t.answers[dir] == nil {
				t.answers[dir] = map[string]string{}
			}
			t.answers[dir][rest] = body
		default:
			t.Files[name] = body
		}
	}
	for line := range strings.Lines(s) {
		if n, ok := strings.CutPrefix(strings.TrimSpace(line), "-- "); ok && strings.HasSuffix(n, " --") {
			flush()
			name = strings.TrimSuffix(n, " --")
			continue
		}
		cur.WriteString(line)
	}
	flush()
	t.right = t.answers["fix"] == nil
	if rest, ok := strings.CutPrefix(t.Prompt, "pad: "); ok {
		n, prompt, _ := strings.Cut(rest, "\n")
		size, _ := strconv.Atoi(n)
		t.Prompt = filler(size) + "\n" + strings.TrimSpace(prompt)
	}
	return t
}

// filler is about n bytes of plausible code from elsewhere in the project,
// the same every time.
func filler(n int) string {
	nouns := []string{"order", "ticket", "parcel", "invoice", "user", "room", "badge", "report", "shift", "token"}
	verbs := []string{"load", "merge", "rank", "split", "check", "group", "trim", "queue"}
	var b strings.Builder
	b.WriteString("Some other files from this project, for context. They work and don't need changes.\n")
	for i := 0; b.Len() < n; i++ {
		v, o := verbs[i%len(verbs)], nouns[(i*7+i/8)%len(nouns)]
		fmt.Fprintf(&b, `
// lib/%[1]s-%[2]s-%[3]d.js
const LIMIT_%[3]d = %[4]d;

function %[1]s%[5]s%[3]d(list, options = {}) {
  const max = options.max ?? LIMIT_%[3]d;
  const kept = list.filter((%[2]s) => %[2]s.size <= max && !%[2]s.archived);
  kept.sort((a, b) => b.updated - a.updated || a.id - b.id);
  return kept.slice(0, options.first ?? %[6]d);
}

module.exports = { %[1]s%[5]s%[3]d };
`, v, o, i, 40+i*13%700, strings.ToUpper(o[:1])+o[1:], 5+i%20)
	}
	return b.String()
}
