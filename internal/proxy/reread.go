package proxy

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"maps"
	"slices"
	"strings"
	"time"
)

// Why a prompt was read again although the server had seen it.
const (
	SystemChanged  = "system prompt changed"
	ToolsChanged   = "tools changed"
	MessageChanged = "earlier message changed"
	// the client sent the same start, so it's the server: another client
	// pushed it out, or the chat template rewrites older turns
	NotReused = "cache not reused"
	// ollama moves it up to the others, ahead of everything already read
	SystemAdded = "system message added"
)

const (
	rereadMin  = 4000 // tokens, less is over before anyone wonders
	shapesKept = 16   // per model, a few agents with subagents
)

// shape is a request's prompt as hashes, in the order servers put it:
// system, tools, messages. Nothing from the text is kept.
type shape struct {
	sys, tools, msgs []piece
	size             int // bytes
	late             int // system messages after the first user message
	done             time.Time
}

type piece struct {
	hash uint64
	size int
}

func newPiece(s string) piece { return piece{maphash.String(seed, s), len(s)} }

// readShape is false for a body without messages, like /api/generate.
func readShape(body []byte) (shape, bool) {
	var b struct {
		System       json.RawMessage   `json:"system"`       // anthropic
		Instructions string            `json:"instructions"` // responses
		Tools        []json.RawMessage `json:"tools"`
		Messages     []json.RawMessage `json:"messages"`
		Input        json.RawMessage   `json:"input"`
	}
	if json.Unmarshal(body, &b) != nil {
		return shape{}, false
	}
	if b.Messages == nil && json.Unmarshal(b.Input, &b.Messages) != nil {
		b.Messages = []json.RawMessage{b.Input} // a plain string
	}
	if len(b.Messages) == 0 || len(b.Messages[0]) == 0 {
		return shape{}, false
	}
	var sh shape
	sys := textOf(b.System) + b.Instructions
	for _, m := range b.Messages {
		var head chatMsg
		json.Unmarshal(m, &head)
		if len(sh.msgs) == 0 && (head.Role == "system" || head.Role == "developer") {
			sys += textOf(head.Content)
			continue
		}
		if head.Role == "system" || head.Role == "developer" {
			sh.late++
		}
		sh.msgs = append(sh.msgs, newPiece(msgKey(m)))
	}
	// in sentences, to tell a changed date from another agent
	for sys != "" {
		n := strings.IndexAny(sys, ".\n") + 1
		if n == 0 {
			n = len(sys)
		}
		sh.sys = append(sh.sys, newPiece(sys[:n]))
		sys = sys[n:]
	}
	for _, t := range b.Tools {
		sh.tools = append(sh.tools, newPiece(string(uncached(t))))
	}
	for _, ps := range [][]piece{sh.sys, sh.tools, sh.msgs} {
		for _, p := range ps {
			sh.size += p.size
		}
	}
	return sh, true
}

// msgKey is the same for two messages that say the same. Claude Code moves
// its cache marks to the newest message every turn, and a message goes
// from a list of parts to a plain string when it loses them.
func msgKey(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return string(raw)
	}
	var sb strings.Builder
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if k == "cache_control" {
			continue
		}
		sb.WriteString(k + "\x00")
		var ps []json.RawMessage
		var s string
		switch {
		case k == "content" && json.Unmarshal(m[k], &s) == nil:
			sb.WriteString(s)
		case k == "content" && json.Unmarshal(m[k], &ps) == nil:
			for _, p := range ps {
				var t struct {
					Type, Text string
				}
				if json.Unmarshal(p, &t); strings.HasSuffix(t.Type, "text") {
					sb.WriteString(t.Text)
				} else {
					sb.Write(uncached(p))
				}
			}
		default:
			sb.Write(uncached(m[k]))
		}
		sb.WriteByte(0)
	}
	return sb.String()
}

// uncached takes the cache marks out. In text the quotes are escaped, so
// it can't match there.
func uncached(raw []byte) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) == nil {
		raw = b.Bytes()
	}
	key := []byte(`"cache_control":{`)
	for {
		i := bytes.Index(raw, key)
		if i < 0 {
			return raw
		}
		n := bytes.IndexByte(raw[i:], '}')
		if n < 0 {
			return raw
		}
		before, after := raw[:i], raw[i+n+1:]
		if bytes.HasPrefix(after, []byte(",")) {
			after = after[1:]
		} else {
			before = bytes.TrimSuffix(before, []byte(","))
		}
		raw = slices.Concat(before, after)
	}
}

// after compares a prompt with an earlier one: the bytes up to the first
// difference, all the bytes they share, and what the difference is in.
// why is "" when this one only adds to the old, or is another agent's.
func (sh shape) after(old shape) (prefix, shared int, why string) {
	same := true
	for _, s := range []struct {
		now, was []piece
		why      string
	}{{sh.sys, old.sys, SystemChanged}, {sh.tools, old.tools, ToolsChanged}, {sh.msgs, old.msgs, MessageChanged}} {
		n := 0
		for n < len(s.now) && n < len(s.was) && s.now[n] == s.was[n] {
			n++
		}
		seen := map[piece]bool{}
		for _, p := range s.was {
			seen[p] = true
		}
		size, here := 0, 0
		for i, p := range s.now {
			size += p.size
			if seen[p] {
				here += p.size
			}
			if same && i < n {
				prefix += p.size
			}
		}
		shared += here
		if !same {
			continue
		}
		if s.why == MessageChanged {
			same = n == len(s.was)
		} else {
			same = n == len(s.was) && n == len(s.now)
		}
		if same {
			continue
		}
		// another agent can come with the same tools, but not the same system
		// prompt
		if s.why != SystemChanged || here*2 >= size {
			why = s.why
		}
	}
	return prefix, shared, why
}

// forget drops the prompts of models that were unloaded or came back with
// another context, and with them their cache. Clients can use a name mtop
// doesn't know, so when anything changed only sure ones stay.
func (s *Store) forget(now []ModelInfo) {
	was := map[string]int{}
	for _, m := range s.models {
		was[m.Name] = m.Ctx
	}
	stay := map[string]bool{}
	for _, m := range now {
		if ctx, ok := was[m.Name]; ok && ctx == m.Ctx {
			stay[m.Name] = true
		}
	}
	if len(stay) == len(was) {
		return
	}
	maps.DeleteFunc(s.shapes, func(name string, _ []shape) bool { return !stay[name] })
}

// reread is how many tokens of a prompt the server read although it had
// seen them, and why. 0 when it had no choice, or doesn't report its cache.
func (s *Store) reread(r Request, sh shape, started time.Time) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.shapes[r.Model]
	if r.Load > time.Second { // just loaded, nothing was cached
		old = nil
	}
	sh.done = r.When
	if s.shapes == nil {
		s.shapes = map[string][]shape{}
	}
	s.shapes[r.Model] = append(old[max(0, len(old)-shapesKept+1):len(old):len(old)], sh)

	// over the context the server drops old messages, which has its own line
	if r.Cached == nil || sh.size == 0 || r.Overflowed() || r.PromptTk-*r.Cached < rereadMin {
		return 0, ""
	}
	tokens := func(bytes int) int { return int(float64(bytes) / float64(sh.size) * float64(r.PromptTk)) }
	var reusable, most, lost, late int
	var why string
	for _, o := range old {
		if o.done.After(started) { // not in the cache yet when this one came
			continue
		}
		p, all, w := sh.after(o)
		if p > reusable {
			reusable, late = p, o.late
		}
		if all > most {
			most, why, lost = all, w, all-p
		}
	}
	read := r.PromptTk - *r.Cached
	if n := tokens(reusable) - *r.Cached; n >= rereadMin && *r.Cached < tokens(reusable)/2 {
		if sh.late > late {
			return min(n, read), SystemAdded
		}
		return min(n, read), NotReused
	}
	if n := min(tokens(lost), read); why != "" && n >= rereadMin {
		return n, why
	}
	return 0, ""
}
