// Package chat holds a conversation with tools against a local server:
// Ollama's own /api/chat, or the OpenAI-style route the others speak.
package chat

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Client struct {
	Base   string // Ollama's root url, or an OpenAI-style one ending in /v1
	Ollama bool
	HC     *http.Client // nil means the default, the context sets the deadline
}

type Opts struct {
	Model  string
	Ctx    int // context to load with, Ollama only: the OpenAI route can't set it
	MaxTok int
	Seed   int
	Temp   float64
}

type Tool struct {
	Name   string
	Desc   string
	Params json.RawMessage // JSON schema
}

// Call is one tool call. Args is what the model wrote, so on the OpenAI
// route it may not be valid JSON; Ollama parses it before we see it.
type Call struct {
	ID   string
	Name string
	Args string
}

type Msg struct {
	Role     string
	Content  string
	Thinking string
	Calls    []Call
	CallID   string // on a tool message, the call it answers
	Name     string // and that call's tool
}

type Reply struct {
	Msg
	Cut      bool // stopped at the token limit
	PromptTk int
	Cached   int // prompt tokens the server already had, if it says
	OutTk    int
	Load     time.Duration // Ollama only
	TTFT     time.Duration // first token of any kind, model load included
	Total    time.Duration
	Prefill  float64 // prompt tok/s, 0 unless the server times it
	Decode   float64 // output tok/s
}

// ErrNoTools means the server turned the request down because the model,
// or how it was started, has no tool support.
var ErrNoTools = errors.New("no tool support")

func (c *Client) Chat(ctx context.Context, o Opts, msgs []Msg, tools []Tool) (Reply, error) {
	path, body := "/chat/completions", oaiBody(o, msgs, tools)
	if c.Ollama {
		path, body = "/api/chat", ollamaBody(o, msgs, tools)
	}
	b, err := json.Marshal(body)
	if err != nil {
		return Reply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.Base, "/")+path, bytes.NewReader(b))
	if err != nil {
		return Reply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	hc := c.HC
	if hc == nil {
		hc = http.DefaultClient
	}
	start := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return Reply{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Reply{}, readErr(resp)
	}
	p := &parser{start: start}
	line := p.oai
	if c.Ollama {
		line = p.ollama
	}
	// a write_file call arrives from Ollama as one line, whole file included
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for !p.done && sc.Scan() {
		if err := line(bytes.TrimSpace(sc.Bytes())); err != nil {
			return Reply{}, err
		}
	}
	if err := sc.Err(); err != nil {
		return Reply{}, err
	}
	if !p.done {
		return Reply{}, io.ErrUnexpectedEOF
	}
	return p.reply(), nil
}

func readErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	msg := errText(b)
	if msg == "" {
		msg = resp.Status
	}
	low := strings.ToLower(msg)
	// ollama: "does not support tools". llama.cpp without --jinja:
	// "tools param requires --jinja flag". vLLM: '"auto" tool choice
	// requires --enable-auto-tool-choice'.
	if strings.Contains(low, "does not support tools") || strings.Contains(low, "tools param requires") || strings.Contains(low, "enable-auto-tool-choice") {
		return fmt.Errorf("%w: %s", ErrNoTools, msg)
	}
	return errors.New(msg)
}

// errText digs the message out of {"error":"..."} or {"error":{"message":"..."}}.
func errText(b []byte) string {
	var e struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	if json.Unmarshal(b, &e) != nil {
		return strings.TrimSpace(string(b))
	}
	var s string
	if json.Unmarshal(e.Error, &s) == nil && s != "" {
		return s
	}
	var o struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(e.Error, &o) == nil && o.Message != "" {
		return o.Message
	}
	return e.Message
}

type obj = map[string]any

func toolDefs(tools []Tool) []obj {
	var out []obj
	for _, t := range tools {
		out = append(out, obj{"type": "function", "function": obj{
			"name": t.Name, "description": t.Desc, "parameters": t.Params,
		}})
	}
	return out
}

// history can carry a call whose arguments never parsed. Servers reject
// those when they come back, so they go back empty.
func validArgs(s string) string {
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(s), &m) != nil || m == nil {
		return "{}"
	}
	return s
}

func ollamaBody(o Opts, msgs []Msg, tools []Tool) obj {
	var ms []obj
	for _, m := range msgs {
		j := obj{"role": m.Role, "content": m.Content}
		if m.Thinking != "" {
			j["thinking"] = m.Thinking
		}
		if m.Name != "" {
			j["tool_name"] = m.Name
		}
		if m.CallID != "" {
			j["tool_call_id"] = m.CallID
		}
		var calls []obj
		for _, c := range m.Calls {
			calls = append(calls, obj{"id": c.ID, "function": obj{"name": c.Name, "arguments": json.RawMessage(validArgs(c.Args))}})
		}
		if calls != nil {
			j["tool_calls"] = calls
		}
		ms = append(ms, j)
	}
	opts := obj{"seed": o.Seed, "temperature": o.Temp}
	if o.Ctx > 0 {
		opts["num_ctx"] = o.Ctx
	}
	if o.MaxTok > 0 {
		opts["num_predict"] = o.MaxTok
	}
	b := obj{"model": o.Model, "messages": ms, "stream": true, "options": opts}
	if len(tools) > 0 {
		b["tools"] = toolDefs(tools)
	}
	return b
}

func oaiBody(o Opts, msgs []Msg, tools []Tool) obj {
	var ms []obj
	for _, m := range msgs {
		j := obj{"role": m.Role, "content": m.Content}
		if m.Thinking != "" {
			j["reasoning_content"] = m.Thinking
		}
		if m.CallID != "" {
			j["tool_call_id"] = m.CallID
		}
		var calls []obj
		for _, c := range m.Calls {
			calls = append(calls, obj{"id": c.ID, "type": "function", "function": obj{"name": c.Name, "arguments": validArgs(c.Args)}})
		}
		if calls != nil {
			j["tool_calls"] = calls
		}
		ms = append(ms, j)
	}
	b := obj{"model": o.Model, "messages": ms, "stream": true, "seed": o.Seed, "temperature": o.Temp,
		"stream_options": obj{"include_usage": true}}
	if o.MaxTok > 0 {
		b["max_tokens"] = o.MaxTok
	}
	if len(tools) > 0 {
		b["tools"] = toolDefs(tools)
	}
	return b
}

type parser struct {
	start, first time.Time
	text, think  strings.Builder
	calls        []Call
	args         []*strings.Builder // OpenAI-style: arguments come in pieces, by index
	slot         map[int]int        // the server's index to ours
	r            Reply
	done         bool
}

func (p *parser) token() {
	if p.first.IsZero() {
		p.first = time.Now()
	}
}

func (p *parser) ollama(line []byte) error {
	if len(line) == 0 {
		return nil
	}
	var c struct {
		Error   string `json:"error"`
		Message struct {
			Content  string `json:"content"`
			Thinking string `json:"thinking"`
			Calls    []struct {
				ID       string `json:"id"`
				Function struct {
					Name string          `json:"name"`
					Args json.RawMessage `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		Done       bool   `json:"done"`
		Reason     string `json:"done_reason"`
		Load       int64  `json:"load_duration"`
		PromptN    int    `json:"prompt_eval_count"`
		PromptTime int64  `json:"prompt_eval_duration"`
		EvalN      int    `json:"eval_count"`
		EvalTime   int64  `json:"eval_duration"`
	}
	if err := json.Unmarshal(line, &c); err != nil {
		return fmt.Errorf("bad response line: %w", err)
	}
	if c.Error != "" {
		return errors.New(c.Error)
	}
	m := c.Message
	if m.Content != "" || m.Thinking != "" || len(m.Calls) > 0 {
		p.token()
	}
	p.text.WriteString(m.Content)
	p.think.WriteString(m.Thinking)
	for _, t := range m.Calls {
		p.calls = append(p.calls, Call{ID: t.ID, Name: t.Function.Name, Args: string(t.Function.Args)})
	}
	if c.Done {
		p.done = true
		p.r.Cut = c.Reason == "length"
		p.r.Load = time.Duration(c.Load)
		p.r.PromptTk, p.r.OutTk = c.PromptN, c.EvalN
		p.r.Prefill, p.r.Decode = rate(c.PromptN, c.PromptTime), rate(c.EvalN, c.EvalTime)
	}
	return nil
}

func rate(n int, ns int64) float64 {
	if ns <= 0 {
		return 0
	}
	return float64(n) / (float64(ns) / 1e9)
}

func (p *parser) oai(line []byte) error {
	data, ok := bytes.CutPrefix(line, []byte("data:"))
	if !ok {
		// some servers put a mid-stream error on a bare line, or after "error:"
		line = bytes.TrimSpace(bytes.TrimPrefix(line, []byte("error:")))
		if bytes.HasPrefix(line, []byte("{")) {
			if s := errText(line); s != "" {
				return errors.New(s)
			}
		}
		return nil
	}
	data = bytes.TrimSpace(data)
	if bytes.Equal(data, []byte("[DONE]")) {
		p.done = true
		return nil
	}
	var c struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Reason string `json:"finish_reason"`
			Delta  struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
				Calls            []struct {
					Index    int    `json:"index"`
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
						Args string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage *struct {
			Prompt  int `json:"prompt_tokens"`
			Out     int `json:"completion_tokens"`
			Details struct {
				Cached int `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
		Timings *struct {
			PromptRate float64 `json:"prompt_per_second"`
			OutRate    float64 `json:"predicted_per_second"`
		} `json:"timings"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("bad response line: %w", err)
	}
	if len(c.Error) > 0 && string(c.Error) != "null" {
		return errors.New(errText(data))
	}
	for _, ch := range c.Choices {
		d := ch.Delta
		think := d.ReasoningContent
		if think == "" {
			think = d.Reasoning
		}
		if d.Content != "" || think != "" || len(d.Calls) > 0 {
			p.token()
		}
		p.text.WriteString(d.Content)
		p.think.WriteString(think)
		for _, t := range d.Calls {
			// a new id is a new call, for servers that number every
			// parallel call 0
			i, ok := p.slot[t.Index]
			if !ok || (t.ID != "" && p.calls[i].ID != "" && t.ID != p.calls[i].ID) {
				if p.slot == nil {
					p.slot = map[int]int{}
				}
				i = len(p.calls)
				p.slot[t.Index] = i
				p.calls = append(p.calls, Call{})
				p.args = append(p.args, &strings.Builder{})
			}
			if t.ID != "" {
				p.calls[i].ID = t.ID
			}
			if t.Function.Name != "" {
				p.calls[i].Name = t.Function.Name
			}
			p.args[i].WriteString(t.Function.Args)
		}
		if ch.Reason == "length" {
			p.r.Cut = true
		}
	}
	if u := c.Usage; u != nil {
		p.r.PromptTk, p.r.OutTk, p.r.Cached = u.Prompt, u.Out, u.Details.Cached
	}
	if t := c.Timings; t != nil {
		p.r.Prefill, p.r.Decode = t.PromptRate, t.OutRate
	}
	return nil
}

func (p *parser) reply() Reply {
	r := p.r
	r.Total = time.Since(p.start)
	if !p.first.IsZero() {
		r.TTFT = p.first.Sub(p.start)
		// no timings from the server: the first token is out before the
		// clock starts, so it doesn't count
		if w := r.Total - r.TTFT; r.Decode == 0 && r.OutTk > 1 && w > 0 {
			r.Decode = float64(r.OutTk-1) / w.Seconds()
		}
	}
	for i, a := range p.args {
		p.calls[i].Args = a.String()
	}
	for i := range p.calls {
		if p.calls[i].ID == "" {
			p.calls[i].ID = fmt.Sprintf("call_%d", i)
		}
	}
	r.Msg = Msg{Role: "assistant", Content: p.text.String(), Thinking: p.think.String(), Calls: p.calls}
	return r
}
