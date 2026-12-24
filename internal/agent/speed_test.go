package agent

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/eladser/mtop/internal/chat"
	"github.com/eladser/mtop/internal/gpu"
)

func TestSpeeds(t *testing.T) {
	var prompts []int
	starts := map[string]bool{}
	m := Model{Ctx: 20 << 10, Chat: func(_ context.Context, o chat.Opts, ms []chat.Msg, _ []chat.Tool) (chat.Reply, error) {
		n := len(ms[0].Content) / 4 // this one packs more text into a token than we assume
		prompts = append(prompts, n)
		starts[ms[0].Content[:20]] = true
		// no prefill rate, like LM Studio
		return chat.Reply{PromptTk: n, Cached: 100, OutTk: o.MaxTok, Decode: float64(50 + len(prompts)), TTFT: time.Second}, nil
	}}
	got, err := m.Speeds(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	var ctxs []int
	for _, s := range got {
		ctxs = append(ctxs, s.Ctx)
		if s.Prompt > s.Ctx-speedOut || s.Prompt < s.Ctx*8/10 {
			t.Errorf("ctx %d got a prompt of %d tokens", s.Ctx, s.Prompt)
		}
		if s.Prefill != float64(s.Prompt-100) {
			t.Errorf("prefill %v for %d tokens in a second", s.Prefill, s.Prompt)
		}
	}
	if !slices.Equal(ctxs, []int{4 << 10, 16 << 10, 20 << 10}) || len(prompts) != 7 {
		t.Errorf("sizes %v in %d requests", ctxs, len(prompts))
	}
	if got[0].Decode != 53 {
		t.Errorf("decode %v, want the better of two", got[0].Decode)
	}
	if len(starts) != len(prompts) {
		t.Error("two prompts start the same, a server would reuse the first")
	}
}

func TestSpeedsKeepsWhatItHas(t *testing.T) {
	n := 0
	m := Model{Chat: func(context.Context, chat.Opts, []chat.Msg, []chat.Tool) (chat.Reply, error) {
		if n++; n > 2 {
			return chat.Reply{}, errors.New("exceeds the available context size")
		}
		return chat.Reply{PromptTk: 1000, Prefill: 10, Decode: 10}, nil
	}}
	if got, err := m.Speeds(context.Background(), 1); err != nil || len(got) != 1 {
		t.Errorf("%v, %v", got, err)
	}
}

func TestWatch(t *testing.T) {
	n := 0
	stop := Watch(func() ([]gpu.Stats, error) {
		n++
		g := gpu.Stats{Util: 90, MemUsed: 1000, MemTotal: 8192, Power: 100, Throttle: gpu.ThrottleThermal}
		if n == 2 {
			g.MemUsed = 5000
		}
		if n == 3 {
			return nil, errors.New("busy") // its time counts towards the next reading
		}
		return []gpu.Stats{g, g}, nil
	}, 10*time.Millisecond)
	start := time.Now()
	time.Sleep(150 * time.Millisecond)
	u := stop()
	most := 200 * (time.Since(start) + 20*time.Millisecond).Seconds()
	if u.Peak != 10000 || u.Total != 16384 || u.Throttle != gpu.ThrottleThermal {
		t.Errorf("%+v", u)
	}
	if u.Joules < 200*0.14 || u.Joules > most {
		t.Errorf("%.1f J, want 30 or a little under %.1f", u.Joules, most)
	}
}

func TestCardText(t *testing.T) {
	c := Card{
		Model: "qwen3:8b", Quant: "Q4_K_M", Server: "ollama 0.32.13", GPU: "RTX 4070 12 GB", Ctx: 25 << 10, DefCtx: 4 << 10, Each: 3, CPU: 12,
		Runs:   []Run{{Pass: true, Calls: 5, Valid: 5, Edits: 1, Applied: 1}, {Calls: 1, Valid: 1, End: Looped}},
		Usage:  Usage{Peak: 10240, Total: 12288, Joules: 5400, Throttle: gpu.ThrottlePower},
		Speeds: []Speed{{Ctx: 4 << 10, Prefill: 5210.4, Decode: 88.6, First: 812 * time.Millisecond}, {Ctx: 16 << 10, Decode: 71, First: 3 * time.Second}},
	}
	want := `qwen3:8b  Q4_K_M  ollama 0.32.13  RTX 4070 12 GB  ctx 25k  12% on CPU  3 runs a task
on its own this server loads it with ctx 4k, so set num_ctx to get these results


  tasks       1/2
  tool calls  6/6 valid
  edits       1/1 applied
  loops       1/2 runs
  quit early  0/2 runs
  gpu         peak 10.0 of 12 GB, 1.5 Wh per finished task, slowed down by the power supply

  ctx           prefill         decode  first token
  4k         5210 tok/s       89 tok/s         0.8s
  16k                 -       71 tok/s         3.0s
`
	if got := c.Head() + c.Foot() + c.SpeedTable(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if s := Compare([]Card{c, {Model: "b"}}, Tasks()); !strings.Contains(s, "1/2") || !strings.Contains(s, "qwen3:8b") {
		t.Error(s)
	}
}
