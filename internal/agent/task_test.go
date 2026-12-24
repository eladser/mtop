package agent

import (
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/eladser/mtop/internal/agent/js"
)

// js.Run starts this binary again to get its child process.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == js.Arg {
		if err := js.Child(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// Every task's test has to fail on the untouched project, pass on the
// reference fix and catch each wrong answer.
func TestTasksJudgeRight(t *testing.T) {
	tasks := Tasks()
	if len(tasks) != 10 {
		t.Fatalf("%d tasks", len(tasks))
	}
	for _, task := range tasks {
		t.Run(task.ID, func(t *testing.T) {
			t.Parallel()
			run := func(over map[string]string) js.Result {
				f := maps.Clone(task.Files)
				maps.Copy(f, over)
				r, err := js.Run(f, task.Files, task.Test)
				if err != nil {
					t.Fatal(err)
				}
				return r
			}
			if task.Title == "" || task.Prompt == "" || len(task.Files) == 0 {
				t.Fatal("incomplete task")
			}
			if task.right != (task.ID == "09-leave-it") {
				t.Fatal("no reference fix")
			}
			if r := run(nil); r.Pass != task.right {
				t.Errorf("untouched: pass = %v\n%s", r.Pass, r.Out)
			}
			wrong := 0
			for name, files := range task.answers {
				if strings.HasPrefix(name, "fix") {
					if r := run(files); !r.Pass {
						t.Errorf("%s refused:\n%s", name, r.Out)
					}
					continue
				}
				wrong++
				r := run(files)
				if r.Pass {
					t.Errorf("%s accepted", name)
				}
				// a wrong answer that doesn't even load proves nothing
				if !strings.Contains(r.Out, "ok   ") {
					t.Errorf("%s fails everything:\n%s", name, r.Out)
				}
			}
			if wrong < 2 {
				t.Errorf("%d wrong answers, want 2 or more", wrong)
			}
			for n, s := range task.Files {
				if strings.Contains(s, "\r") {
					t.Errorf("%s has CRLF line endings, edits won't match", n)
				}
			}
		})
	}
}

func TestLongTaskIsLong(t *testing.T) {
	p := Tasks()[9].Prompt
	if len(p) < 70000 || len(p) > 72000 || !strings.Contains(p, "in paging.js, page numbers start at 1") {
		t.Fatalf("%d bytes", len(p))
	}
}
