package agent

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eladser/mtop/internal/chat"
)

func TestVerdict(t *testing.T) {
	var ids []string
	for _, x := range Tasks() {
		ids = append(ids, x.ID)
	}
	for _, id := range bigger {
		if !slices.Contains(ids, id) {
			t.Errorf("no task %s", id)
		}
	}
	// card passes the given number of small and bigger runs, one run a task
	// times three, and fails the rest the same way
	card := func(small, big int, bad Run) Card {
		c := Card{Each: 3}
		for _, id := range ids {
			left := &small
			if slices.Contains(bigger, id) {
				left = &big
			}
			for range 3 {
				r := bad
				if *left > 0 {
					r = Run{Pass: true, End: Done}
				}
				*left--
				r.Task = id
				c.Runs = append(c.Runs, r)
			}
		}
		return c
	}
	text := Run{End: Done, AsText: 1}
	miss := Run{End: Looped, Calls: 5, Valid: 5, Edits: 4, NoMatch: 4}
	oneBad := card(24, 5, Run{End: Timeout, Calls: 3})
	oneBad.Runs[len(oneBad.Runs)-1] = Run{Task: oneBad.Runs[len(oneBad.Runs)-1].Task, End: Looped, Calls: 12, Edits: 12, NoMatch: 12}
	broke := card(24, 18, text)
	for i := range broke.Runs {
		if broke.Runs[i].Task == "09-leave-it" {
			broke.Runs[i] = Run{Task: "09-leave-it", End: Done, Calls: 3, Touched: true}
		}
	}
	for _, c := range []struct {
		card      Card
		want, why string
	}{
		{card(24, 18, text), "good for small fixes and bigger jobs", ""},
		{card(24, 13, Run{End: Turns, Calls: 9}), "good for small fixes, hit and miss on bigger jobs", "5 of 5 failed runs hit a limit"},
		{card(21, 13, text), "good for small fixes, hit and miss on bigger jobs", "8 of 8 failed runs wrote tool calls as text"},
		{card(20, 4, miss), "good for small fixes, not good for bigger jobs", "72 of 72 edits in failed runs didn't match"},
		{card(17, 18, miss), "hit and miss on small fixes, good for bigger jobs", "28 of 28 edits"},
		{card(17, 4, miss), "hit and miss on small fixes, not good for bigger jobs", "84 of 84 edits"},
		{card(0, 0, Run{End: Failed}), "not usable", "the server couldn't read"},
		{oneBad, "good for small fixes, not good for bigger jobs", "12 of 13 failed runs ran out of time"},
		{broke, "good for small fixes and bigger jobs", "3 of 3 failed runs changed code that was already right"},
		{card(2, 0, Run{End: Done, Calls: 3}), "not usable", "said it was done when it wasn't"},
		{card(0, 0, Run{End: Done}), "not usable", "never called a tool"},
		{card(24, 13, Run{End: Timeout, Calls: 3}), "good for small", "-timeout"},
	} {
		got, why := c.card.Verdict()
		if !strings.HasPrefix(got, c.want) || !strings.Contains(why, c.why) || (c.why == "") != (why == "") {
			t.Errorf("%q, %q\nwant %q, %q", got, why, c.want, c.why)
		}
	}

	slow := card(24, 13, Run{End: Timeout, Calls: 3})
	slow.CPU = 38
	if _, why := slow.Verdict(); !strings.Contains(why, "38% of the model on CPU") {
		t.Errorf("slow: %q", why)
	}
	verdict := func(c Card) string {
		v, _ := c.Verdict()
		return v
	}
	full := card(24, 18, text)
	cut := full
	cut.Runs = full.Runs[:len(full.Runs)-1]
	if got := verdict(cut); got != "" {
		t.Errorf("stopped before the last run: %q", got)
	}
	cut.Runs, cut.Skipped = slices.DeleteFunc(slices.Clone(full.Runs), func(r Run) bool { return r.Task == "10-long-context" }), []string{"10-long-context"}
	if got := verdict(cut); got != "good for small fixes and bigger jobs (1 task didn't fit the context)" {
		t.Errorf("skipped: %q", got)
	}
	full.Each = 1
	if got := verdict(full); got != "needs 3 runs a task" {
		t.Errorf("one run: %q", got)
	}
}

func TestNoEscapeCodes(t *testing.T) {
	r := Run{Calls: 4, Valid: 1, End: Looped, LoopOn: "\x1b[31mrm\x1b[0m"}
	if got := reason(Task{}, r); strings.ContainsRune(got, 0x1b) {
		t.Errorf("%q", got)
	}
}

// Hanging after a look at code that's already right isn't leaving it alone.
func TestRightNeedsAnAnswer(t *testing.T) {
	i := slices.IndexFunc(Tasks(), func(t Task) bool { return t.right })
	task := Tasks()[i]
	m := fake(func(t Task, _ int, _ string) chat.Msg {
		return does(call("read_file", "path", slices.Sorted(maps.Keys(t.Files))[0]))
	})
	m.Timeout = 200 * time.Millisecond
	reads := m.Chat
	m.Chat = func(ctx context.Context, o chat.Opts, ms []chat.Msg, ts []chat.Tool) (chat.Reply, error) {
		if len(ms) > 2 {
			<-ctx.Done()
			return chat.Reply{}, ctx.Err()
		}
		return reads(ctx, o, ms, ts)
	}
	r, err := m.Try(context.Background(), task, 1)
	if err != nil {
		t.Fatal(err)
	}
	if r.Pass || r.End != Timeout || r.Valid != 1 {
		t.Errorf("%+v", r)
	}
}
