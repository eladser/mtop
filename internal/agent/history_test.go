package agent

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// scored has 3 runs of each task and passes the first n of them.
func scored(n int, at time.Time) Card {
	c := Card{Version: Version, Time: at, Model: "qwen3:8b", Server: "ollama 0.32.13", Driver: "610.1", Ctx: 32 << 10, Each: 3,
		Speeds: []Speed{{Ctx: 4 << 10, Decode: 100}, {Ctx: 32 << 10, Decode: 60}}}
	for _, t := range Tasks() {
		for range 3 {
			c.Runs = append(c.Runs, Run{Task: t.ID, Pass: len(c.Runs) < n, End: Done, Calls: 2, Valid: 2, Edits: 1})
		}
	}
	return c
}

func TestWilson(t *testing.T) {
	// worked out by hand for 37 of 42
	if lo, hi := wilson(37, 42); math.Abs(lo-0.750) > 0.001 || math.Abs(hi-0.948) > 0.001 {
		t.Errorf("%.4f to %.4f", lo, hi)
	}
	for _, c := range []struct {
		a, z int
		more bool
		want string
	}{
		{18, 21, true, "no clear change"},
		{21, 37, true, "better"},
		{37, 21, true, "worse"},
		{0, 12, false, "worse"},
		{12, 0, false, "better"},
		{0, 0, false, "no clear change"},
	} {
		if got := judge(c.a, 42, c.z, 42, c.more); got != c.want {
			t.Errorf("%d to %d: %s, want %s", c.a, c.z, got, c.want)
		}
	}
	if got := judge(0, 0, 42, 42, true); got != "no clear change" {
		t.Errorf("from nothing: %s", got)
	}
}

func TestHistory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a[1]", "agent")
	if cs, err := Saved(dir, "x"); err != nil || cs != nil {
		t.Errorf("no folder yet: %v, %v", cs, err)
	}
	day := time.Date(2026, 12, 24, 5, 0, 0, 0, time.UTC)
	first, quick, second := scored(21, day), scored(3, day.Add(time.Hour)), scored(37, day.Add(48*time.Hour))
	quick.Runs, quick.Each = quick.Runs[:1], 1
	stale := scored(42, day.Add(24*time.Hour))
	stale.Version--
	other := scored(42, day.Add(72*time.Hour))
	other.Model = "../up/x:1" + strings.Repeat("long", 100)
	first.Timeout, second.Timeout = 15*time.Minute, time.Minute
	second.Server, second.Speeds[1].Decode = "ollama 0.33.0", 75
	for _, c := range []Card{second, first, quick, stale, other} {
		if err := c.Save(dir); err != nil {
			t.Fatal(err)
		}
	}
	if fs, _ := os.ReadDir(dir); len(fs) != 5 {
		t.Fatalf("saved %v", fs)
	}
	if err := os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := Saved(dir, "qwen3:8b")
	if err == nil || !strings.Contains(err.Error(), "bad.json") {
		t.Errorf("a broken file went by without a word: %v", err)
	}
	if len(got) != 4 || !got[3].Time.Equal(second.Time) {
		t.Fatalf("%d cards, last from %v", len(got), got[len(got)-1].Time)
	}
	// neither the quick run nor the old task set counts
	old, ok := Previous(got)
	if !ok || !old.Time.Equal(first.Time) {
		t.Fatalf("compares with %v", old.Time)
	}
	s := Change(old, got[3])
	for _, want := range []string{
		"server            ollama 0.32.13 -> ollama 0.33.0",
		"tasks             21/42 -> 37/42      better",
		"time per run      15m0s -> 1m0s",
		"loops             0/42 -> 0/42        no clear change",
		"decode at 32k     60 tok/s -> 75 tok/s",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "driver") {
		t.Errorf("the driver is the same:\n%s", s)
	}
	if _, ok := Previous(got[:1]); ok {
		t.Error("compared a card with nothing before it")
	}
}

// A task only one of the two had room for stays out of the counts.
func TestChangeSkipped(t *testing.T) {
	old, now := scored(42, time.Now()), scored(42, time.Now())
	now.Runs, now.Skipped = now.Runs[:39], []string{"14-old-docs"}
	if s := Change(old, now); !strings.Contains(s, "39/39 -> 39/39") || !strings.Contains(s, "same setup") {
		t.Error(s)
	}
}
