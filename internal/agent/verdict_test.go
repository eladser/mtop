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
		var c Card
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
	for _, c := range []struct {
		card      Card
		want, why string
	}{
		{card(24, 18, text), "good for small fixes and bigger jobs", ""},
		{card(24, 13, Run{End: Turns, Calls: 9}), "good for small fixes, hit and miss on bigger jobs", "5 of 5 failed runs hit a limit"},
		{card(21, 13, text), "good for small fixes, hit and miss on bigger jobs", "8 of 8 failed runs wrote tool calls as text"},
		{card(20, 4, miss), "good for small fixes, not for bigger jobs", "72 of 72 edits in failed runs didn't match"},
		{card(17, 18, miss), "hit and miss, even on small fixes", "28 of 28 edits"},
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
	part := card(24, 18, text)
	part.Runs = part.Runs[:9]
	if got, _ := part.Verdict(); got != "" {
		t.Errorf("a verdict on three tasks: %q", got)
	}
	part.Skipped = ids[9:10]
	if got, _ := part.Verdict(); got != "none, the context is too small for 1 task" {
		t.Errorf("skipped: %q", got)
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
