package proxy

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"math"
	"reflect"
	"slices"
	"strconv"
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
}

type toolDef struct {
	Name       string          `json:"name"`
	Parameters json.RawMessage `json:"parameters"`
}

type tool struct {
	toolDef
	Function toolDef         `json:"function"`
	Schema   json.RawMessage `json:"input_schema"` // anthropic
	Tools    []tool          `json:"tools"`        // of a responses namespace
}

// message is every shape at once: ollama, openai and anthropic chat
// messages, and /v1/responses items.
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
	Tools     []tool          `json:"tools"` // found by a tool search
}

// part of an anthropic message. Calls sit in the assistant's content and
// their results in the user's.
type part struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// parts picks the ones of a type out of a message's content.
func parts(content json.RawMessage, typ string) []part {
	if len(content) == 0 || content[0] != '[' {
		return nil
	}
	var ps []part
	json.Unmarshal(content, &ps)
	return slices.DeleteFunc(ps, func(p part) bool { return p.Type != typ })
}

var seed = maphash.MakeSeed()

// readTurn is false for a request without tools. Nothing from the body is
// kept but tool names, arguments and results only go into hashes.
func readTurn(body []byte) (Turn, bool) {
	if !bytes.Contains(body, []byte(`"tools"`)) {
		return Turn{}, false
	}
	var b struct {
		Tools    []tool          `json:"tools"`
		Messages []message       `json:"messages"`
		Input    json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &b) != nil || len(b.Tools) == 0 {
		return Turn{}, false
	}
	if b.Messages == nil {
		json.Unmarshal(b.Input, &b.Messages) // a plain string has no calls in it
	}
	tools := map[string]schema{}
	addTools(tools, b.Tools)
	for _, m := range b.Messages {
		addTools(tools, m.Tools)
	}

	var calls []toolCall // since the user last spoke
	var results []string // of those calls, "" while missing
	last := 0            // where the newest message with calls starts
	grouped := false     // responses items: the next call is part of the same message
	answered := false    // the agent said something without calling a tool
	byID := map[string]int{}
	next := 0 // the oldest call without a result in the newest message
	add := func(name string, args json.RawMessage, id string) {
		if id != "" {
			byID[id] = len(calls)
		}
		calls = append(calls, toolCall{name, args})
		results = append(results, "")
		answered = false
	}
	// files a result under its call, in order for clients that send no id
	settle := func(id string, out json.RawMessage) {
		i, ok := byID[id]
		if id == "" {
			i, ok = next, next < len(calls)
			next++
		}
		if ok {
			results[i] = "=" + string(out)
		}
		answered = false
	}
	for _, m := range b.Messages {
		if m.Type == "reasoning" { // sits between calls made together
			continue
		}
		if m.Type == "function_call" {
			if !grouped {
				last, next = len(calls), len(calls)
			}
			grouped = true
			add(m.Name, m.Arguments, m.CallID)
			continue
		}
		grouped = false
		if m.Role == "assistant" && len(m.ToolCalls) == 0 {
			if uses := parts(m.Content, "tool_use"); len(uses) > 0 {
				last, next = len(calls), len(calls)
				for _, p := range uses {
					add(p.Name, p.Input, p.ID)
				}
				continue
			}
		}
		if m.Role == "user" {
			if res := parts(m.Content, "tool_result"); len(res) > 0 {
				for _, p := range res {
					settle(p.ToolUseID, p.Content)
				}
				continue
			}
		}
		switch {
		case m.Type == "function_call_output":
			settle(m.CallID, m.Output)
		case m.Role == "tool":
			settle(m.ToolCallID, m.Content)
		case m.Role == "assistant" && len(m.ToolCalls) == 0:
			// the end of the job, or a word before a responses call
			answered = true
		case m.Role == "assistant":
			last, next = len(calls), len(calls)
			for _, c := range m.ToolCalls {
				add(c.Function.Name, c.Function.Arguments, c.ID)
			}
		case m.Role == "user" && answered:
			calls, results, last, next, answered = nil, nil, 0, 0, false
			clear(byID)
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
			// sorted, or the name would flip every turn
			a, b := calls[len(calls)-2].name, t.Loop
			t.Loop = min(a, b) + " + " + max(a, b)
		}
		before, _ := repeat.Tail(keys[:last])
		t.NewLoop = before < repeat.Loop
	}
	return t, true
}

func addTools(to map[string]schema, tools []tool) {
	for _, t := range tools {
		addTools(to, t.Tools)
		d := t.Function
		if d.Name == "" {
			d = t.toolDef
		}
		if d.Parameters == nil {
			d.Parameters = t.Schema
		}
		if d.Name == "" { // responses has built-in tools with no name
			continue
		}
		s := parseSchema(d.Parameters)
		if old, dup := to[d.Name]; dup && !reflect.DeepEqual(old, s) {
			s = schema{} // same name in two namespaces, either could be meant
		}
		to[d.Name] = s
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

var jsonTypes = []string{"string", "number", "integer", "boolean", "object", "array", "null"}

func typed(v, typ json.RawMessage) bool {
	var one string
	var any []string
	if json.Unmarshal(typ, &one) == nil {
		any = []string{one}
	} else if json.Unmarshal(typ, &any) != nil {
		return true // no type, or something fancier
	}
	for i, t := range any {
		any[i] = strings.ToLower(t) // gemini writes STRING
		if !slices.Contains(jsonTypes, any[i]) {
			return true
		}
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
	if got == "number" && slices.Contains(any, "integer") {
		f, _ := strconv.ParseFloat(string(v), 64)
		if f == math.Trunc(f) { // 5.0 is an integer too
			return true
		}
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
