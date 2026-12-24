package proxy

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"slices"
	"strings"
	"time"

	"github.com/eladser/mtop/internal/repeat"
)

// Turn is what one request says about the agent behind it. Clients send
// the whole conversation every time, so the last assistant message holds
// the calls the model made the turn before, and the ones further up say
// whether it's going in circles.
type Turn struct {
	Calls, Bad int
	Loop       string // the tool it keeps calling, "" when it isn't
	Times      int
	NewLoop    bool // it wasn't looping a turn ago
}

// Agent is the running count for a model.
type Agent struct {
	Calls, Bad, Loops int
	Loop              string // as of the last turn
	Times             int
	When              time.Time // of the last turn
}

type toolCall struct {
	name string
	args json.RawMessage // an object, or a string holding one
	id   string
}

type toolDef struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

// message is every shape at once: ollama and openai chat messages, and
// /v1/responses items.
type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"tool_call_id"`
	ToolCalls  []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`

	Type      string          `json:"type"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
}

var seed = maphash.MakeSeed()

// readTurn is false for a request without tools. Nothing from the body is
// kept but tool names, arguments and results only go into hashes.
func readTurn(body []byte) (Turn, bool) {
	if !bytes.Contains(body, []byte(`"tools"`)) {
		return Turn{}, false
	}
	var b struct {
		Tools []struct {
			toolDef
			Function toolDef `json:"function"`
		} `json:"tools"`
		Messages []message       `json:"messages"`
		Input    json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &b) != nil || len(b.Tools) == 0 {
		return Turn{}, false
	}
	tools := map[string]schema{}
	for _, t := range b.Tools {
		d := t.Function
		if d.Name == "" {
			d = t.toolDef
		}
		if d.Name != "" { // responses has built-in tools with no name
			tools[d.Name] = parseSchema(d.Parameters)
		}
	}
	if b.Messages == nil {
		json.Unmarshal(b.Input, &b.Messages) // a plain string has no calls in it
	}

	var calls []toolCall // since the user last spoke
	var results []string // of those calls, "" while missing
	last := 0            // where the newest message with calls starts
	grouped := false     // responses items: the next call is part of the same message
	answered := false    // the agent said something without calling a tool
	add := func(name string, args json.RawMessage, id string) {
		calls = append(calls, toolCall{name, args, id})
		results = append(results, "")
		answered = false
	}
	for _, m := range b.Messages {
		if m.Type == "function_call" {
			if !grouped {
				last = len(calls)
			}
			grouped = true
			add(m.Name, m.Arguments, m.CallID)
			continue
		}
		grouped = false
		switch {
		case m.Type == "function_call_output":
			settle(calls, results, m.CallID, m.Output)
		case m.Role == "tool":
			settle(calls, results, m.ToolCallID, m.Content)
		case m.Role == "assistant" && len(m.ToolCalls) == 0:
			// the end of the job, or a word before a responses call
			answered = true
		case m.Role == "assistant":
			last = len(calls)
			for _, c := range m.ToolCalls {
				add(c.Function.Name, c.Function.Arguments, c.ID)
			}
		case m.Role == "user" && answered:
			calls, results, last, answered = nil, nil, 0, false
		}
	}
	if answered {
		return Turn{}, true
	}

	t := Turn{Calls: len(calls) - last}
	keys := make([]uint64, len(calls))
	for i, c := range calls {
		args, ok := object(c.args)
		if i >= last {
			if s, known := tools[c.name]; !ok || !known || !s.fits(args) {
				t.Bad++
			}
		}
		// the same call with a new result is progress
		keys[i] = maphash.String(seed, c.name+"\x00"+string(args)+"\x00"+results[i])
	}
	if n, period := repeat.Tail(keys); n >= repeat.Loop {
		t.Loop, t.Times = calls[len(calls)-1].name, n
		if period == 2 {
			t.Loop = calls[len(calls)-2].name + " + " + t.Loop
		}
		before, _ := repeat.Tail(keys[:last])
		t.NewLoop = before < repeat.Loop
	}
	return t, true
}

// settle files a result under its call: by id, or the oldest one waiting
// for clients that send none.
func settle(calls []toolCall, results []string, id string, out json.RawMessage) {
	for i := range calls {
		if results[i] == "" && (id == "" || calls[i].id == id) {
			results[i] = "=" + string(out)
			return
		}
	}
}

// object unwraps arguments sent as a string and checks they're an object.
// Nothing at all stands for no arguments.
func object(raw json.RawMessage) (json.RawMessage, bool) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage("{}"), true
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw, false
	}
	return b.Bytes(), b.Bytes()[0] == '{'
}

// schema is the part of a tool's JSON schema worth checking: what's
// required and the plain types at the top level.
type schema struct {
	Required   []string `json:"required"`
	Properties map[string]struct {
		Type json.RawMessage `json:"type"`
	} `json:"properties"`
}

func parseSchema(raw json.RawMessage) (s schema) {
	json.Unmarshal(raw, &s) // one we can't read asks for nothing
	return s
}

func (s schema) fits(args json.RawMessage) bool {
	var a map[string]json.RawMessage
	if json.Unmarshal(args, &a) != nil {
		return false
	}
	for _, r := range s.Required {
		if _, ok := a[r]; !ok {
			return false
		}
	}
	for k, v := range a {
		if p, ok := s.Properties[k]; ok && !typed(v, p.Type) {
			return false
		}
	}
	return true
}

func typed(v, typ json.RawMessage) bool {
	var one string
	var any []string
	if json.Unmarshal(typ, &one) == nil {
		any = []string{one}
	} else if json.Unmarshal(typ, &any) != nil {
		return true // no type, or something fancier
	}
	got := "number"
	switch v[0] {
	case '"':
		got = "string"
	case '{':
		got = "object"
	case '[':
		got = "array"
	case 't', 'f':
		got = "boolean"
	case 'n':
		return true // null for an optional argument is common and harmless
	}
	if got == "number" && slices.Contains(any, "integer") && !strings.ContainsAny(string(v), ".eE") {
		return true
	}
	return slices.Contains(any, got)
}

// AddTurn counts a turn under the model that answered it.
func (s *Store) AddTurn(model string, t Turn, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.agents == nil {
		s.agents = map[string]*Agent{}
	}
	a := s.agents[model]
	if a == nil {
		a = &Agent{}
		s.agents[model] = a
	}
	a.Calls += t.Calls
	a.Bad += t.Bad
	if t.NewLoop {
		a.Loops++
	}
	// ponytail: two agents on one model take turns here, key by
	// conversation if that turns out to be common
	a.Loop, a.Times, a.When = t.Loop, t.Times, at
}

// Agents is a copy of the counts per model, since mtop started.
func (s *Store) Agents() map[string]Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]Agent, len(s.agents))
	for k, a := range s.agents {
		out[k] = *a
	}
	return out
}
