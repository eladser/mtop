package agent

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"time"

	"github.com/eladser/mtop/internal/chat"
)

// Speed is how fast the model reads and writes with that much context full.
type Speed struct {
	Ctx     int
	Prompt  int     // tokens it really was
	Prefill float64 // tok/s
	Decode  float64
	First   time.Duration // to the first token
}

const (
	speedOut  = 128 // tokens to write, enough for a steady rate
	speedRoom = 512 // left free for the reply and the chat template
	speedTime = 2 * time.Minute
	slowOnce  = 15 * time.Second // past this one sample is plenty
)

// sizes are the contexts worth measuring, up to and including the loaded one.
func sizes(ctx int) []int {
	if ctx == 0 {
		return []int{4 << 10, 16 << 10, 32 << 10}
	}
	var out []int
	for _, n := range []int{4, 16, 32, 64, 128, 256} {
		if n <<= 10; n < ctx {
			out = append(out, n)
		}
	}
	return append(out, ctx)
}

// Speeds measures each size a few times and keeps the fastest: anything
// else running on the machine only ever makes it slower. It returns what it
// has when a size fails or takes too long, larger ones wouldn't do better.
func (m Model) Speeds(ctx context.Context, samples int) ([]Speed, error) {
	perTk := 3.5 // bytes per token, until the first reply says
	one := func(size int) (Speed, error) {
		want := size - speedRoom
		// random text up front, or the server reuses what it read last time
		text := rand.Text() + "\n" + filler(int(float64(want)*perTk)) +
			"\nIgnore the code above. Count from 1 to 300 in words, one number per line."
		tctx, cancel := context.WithTimeout(ctx, speedTime)
		defer cancel()
		r, err := m.Chat(tctx, chat.Opts{Model: m.Name, Ctx: m.Ctx, MaxTok: speedOut, Seed: 1, Temp: Temp},
			[]chat.Msg{{Role: "user", Content: text}}, nil)
		if err != nil {
			return Speed{}, err
		}
		if r.PromptTk > 0 {
			perTk = float64(len(text)) / float64(r.PromptTk)
		}
		s := Speed{Ctx: size, Prompt: r.PromptTk, Prefill: r.Prefill, Decode: r.Decode, First: r.TTFT}
		if s.Prefill == 0 && r.TTFT > 0 {
			s.Prefill = float64(r.PromptTk-r.Cached) / r.TTFT.Seconds()
		}
		return s, nil
	}

	// the first big prompt after a load is slow, and it sets perTk
	_, err := one(2 << 10)
	var out []Speed
	for _, size := range sizes(m.Ctx) {
		var best Speed
		for i := 0; i < samples && err == nil; i++ {
			var s Speed
			start := time.Now()
			if s, err = one(size); err != nil {
				break
			}
			if s.Prefill > best.Prefill {
				best.Prefill, best.First = s.Prefill, s.First
			}
			best.Decode = max(best.Decode, s.Decode)
			best.Ctx, best.Prompt = size, s.Prompt
			if time.Since(start) > slowOnce {
				break
			}
		}
		if best.Ctx > 0 {
			out = append(out, best)
		}
		if err != nil {
			break
		}
	}
	var gone *url.Error
	if ctx.Err() == nil && (!errors.As(err, &gone) || gone.Timeout()) {
		err = nil
	}
	return out, err
}
