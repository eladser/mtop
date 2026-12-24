package agent

import (
	"encoding/xml"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestMarkdown(t *testing.T) {
	a, b := scored(42, time.Now()), scored(0, time.Now())
	a.GPU, a.Quant, b.Model = "RTX 5090 32 GB", "Q4_K_M", "a|b"
	b.GPU = a.GPU
	s := Markdown([]Card{a, b})
	for _, want := range []string{
		"| qwen3:8b | Q4_K_M | 24/24 | 18/18 | 42/42 | 0/42 | 0/42 | 60 tok/s at 32k | good for small fixes and bigger jobs |\n",
		`| a\|b | - | 0/24 |`,
		"\nollama 0.32.13, RTX 5090 32 GB, ctx 32k, 3 runs a task, task set 1. ",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	// a different setup is said per model
	b.Ctx, b.CPU = 8<<10, 30
	if s := Markdown([]Card{a, b}); !strings.Contains(s, "a|b: ollama 0.32.13, RTX 5090 32 GB, ctx 8k, 30% on CPU, 3 runs a task") {
		t.Error(s)
	}
	b.Runs, b.Stopped, b.Quant = b.Runs[:6], true, "Q4\x1b[31m\nx"
	if s := Markdown([]Card{b}); !strings.Contains(s, "stopped early, 2 of 14 tasks") || !strings.Contains(s, "| Q4[31mx |") || !strings.Contains(s, "| 0/3 | 0/3 | 0/6 |") {
		t.Error(s)
	}
}

func TestSVG(t *testing.T) {
	c := scored(37, time.Now())
	c.Model, c.Quant, c.Server = `<x>&"y"`, "Q4\x1b[31m", "a\x00b"
	s := SVG([]Card{c, scored(42, time.Now())}, Tasks())
	d := xml.NewDecoder(strings.NewReader(s))
	for {
		if _, err := d.Token(); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if full, open := strings.Count(s, `r="5"`), strings.Count(s, `r="4.25"`); full != 79 || open != 5 {
		t.Errorf("%d filled dots and %d hollow ones", full, open)
	}
	if strings.Contains(s, "<x>") {
		t.Error("the model's name isn't escaped")
	}
}
