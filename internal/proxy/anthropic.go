package proxy

import (
	"bytes"
	"encoding/json"
	"time"
)

// anthropicUsage is spread over a stream: message_start has the prompt and
// message_delta the output. Ollama's message_start is only an estimate and
// message_delta repeats it all, llama.cpp gives each number once.
type anthropicUsage struct {
	Input      *int `json:"input_tokens"` // without the cached part
	CacheRead  *int `json:"cache_read_input_tokens"`
	CacheWrite *int `json:"cache_creation_input_tokens"`
	Output     *int `json:"output_tokens"`
}

// add takes what n has and keeps the rest.
func (u *anthropicUsage) add(n *anthropicUsage) {
	if n == nil {
		return
	}
	for _, f := range []struct{ to, from **int }{
		{&u.Input, &n.Input}, {&u.CacheRead, &n.CacheRead}, {&u.CacheWrite, &n.CacheWrite}, {&u.Output, &n.Output},
	} {
		if *f.from != nil {
			*f.to = *f.from
		}
	}
}

func (u anthropicUsage) prompt() int {
	n := 0
	for _, v := range []*int{u.Input, u.CacheRead, u.CacheWrite} {
		if v != nil {
			n += *v
		}
	}
	return n
}

// recordAnthropic reads /v1/messages: a message object, or a stream of
// events whose data lines name their own type.
func (t *tap) recordAnthropic(line []byte) {
	line = bytes.TrimSpace(bytes.TrimPrefix(bytes.TrimSpace(line), []byte("data:")))
	if len(line) == 0 || line[0] != '{' { // "event:" lines
		return
	}
	type block struct {
		Text     string `json:"text"`
		Thinking string `json:"thinking"`
	}
	var c struct {
		Type    string          `json:"type"`
		Model   string          `json:"model"`
		Content []block         `json:"content"`
		Usage   *anthropicUsage `json:"usage"`
		Timings *oaiTimings     `json:"timings"` // llama.cpp
		Delta   block           `json:"delta"`
		Message struct {
			Model string          `json:"model"`
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &c) != nil {
		return
	}
	for _, m := range []string{c.Message.Model, c.Model} {
		if m != "" {
			t.oModel = m
			t.model(m)
		}
	}
	t.aUsage.add(c.Message.Usage)
	t.aUsage.add(c.Usage)
	if c.Timings != nil {
		t.oTimings = c.Timings
	}
	for _, b := range append(c.Content, c.Delta) {
		if b.Text == "" && b.Thinking == "" {
			continue
		}
		t.oDeltas++
		t.tick(1)
		if t.inspect && t.comp.Len() < 2048 {
			t.comp.WriteString(b.Text)
		}
		if t.inspect && t.think.Len() < 2048 {
			t.think.WriteString(b.Thinking)
		}
	}
	if c.Type == "message" || c.Type == "message_stop" {
		t.finishAnthropic()
	}
}

// finishAnthropic also gets streams that broke off. Those have no output
// count yet, so the text chunks stand in for it.
func (t *tap) finishAnthropic() {
	out, guess := 0, false
	if t.aUsage.Output != nil {
		out = *t.aUsage.Output
	}
	if out == 0 {
		out, guess = t.oDeltas, true
	}
	if t.done || out == 0 {
		return
	}
	t.done = true
	wall := time.Since(t.started)
	r := Request{
		When:      time.Now(),
		Path:      t.path,
		Model:     t.oModel,
		PromptTk:  t.aUsage.prompt(),
		Cached:    t.aUsage.CacheRead,
		OutTk:     out,
		Estimated: guess,
		Ctx:       t.store.CtxFor(t.oModel),
		Total:     wall,
	}
	if tm := t.oTimings; tm != nil && tm.PredictedPerSecond > 0 {
		r.TokSec = tm.PredictedPerSecond
	} else {
		r.TokSec = t.rate(out, wall)
	}
	if t.inspect {
		r.Prompt = t.prompt
		r.Completion = clip(t.comp.String())
		r.Thinking = clip(t.think.String())
	}
	t.add(r)
}
