package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/eladser/mtop/internal/chat"
)

const system = `You are a coding agent working on a small JavaScript project. You can only see and change it through the tools. Read a file before you change it. When the job is done, answer with one short sentence and no tool call.`

const (
	maxTurns  = 20
	maxTk     = 32 << 10         // all replies in a run, thinking included
	DefTime   = 15 * time.Minute // 32k tokens at 36 tok/s
	DefCtx    = 32 << 10
	DefRuns   = 3
	promptGap = 6 << 10 // room a task needs on top of its prompt
)

// Temp is above zero so that runs differ. At zero, three runs are mostly
// the same run three times.
const Temp = 0.2

// How a run ended.
const (
	Done    = "done" // the model stopped calling tools
	Looped  = "loop"
	Turns   = "turns"
	Tokens  = "tokens"
	Full    = "context"
	Timeout = "time"
	Failed  = "error" // the server couldn't read what the model wrote
)

// Run is one attempt at one task.
type Run struct {
	Task string
	Pass bool
	End  string
	Err  string `json:",omitempty"`

	Turns  int
	Calls  int
	Valid  int    // known tool, arguments that parse and fit
	AsText int    // replies with a tool call written out as text
	LoopOn string `json:",omitempty"`

	Edits     int
	Applied   int
	NoMatch   int
	ManyMatch int
	NoFile    int
	NoChange  int

	Touched bool // the project isn't as it was
	OutTk   int
	Time    time.Duration
	Msgs    []chat.Msg `json:",omitempty"` // only with -keep

	looked bool // read a file or ran the tests
}

type Model struct {
	Name    string
	Chat    func(ctx context.Context, o chat.Opts, msgs []chat.Msg, tools []chat.Tool) (chat.Reply, error)
	Ctx     int           // 0 when the server decides
	Timeout time.Duration // per run
}

// Warm loads the model and finds out whether it can be tested at all. What
// goes wrong here is about the setup and never becomes a score.
func (m Model) Warm(ctx context.Context) error {
	o := chat.Opts{Model: m.Name, Ctx: m.Ctx, MaxTok: 1, Temp: Temp}
	_, err := m.Chat(ctx, o, []chat.Msg{{Role: "user", Content: "hi"}}, toolDefs())
	return err
}

// Fits is false when the task alone would fill the context.
func (m Model) Fits(t Task) bool {
	return m.Ctx == 0 || len(t.Prompt)/3+promptGap <= m.Ctx
}

// Try gives the model one task. An error means the run doesn't count:
// mtop broke, the server went away or ctx was cancelled.
func (m Model) Try(ctx context.Context, t Task, seed int) (Run, error) {
	r := Run{Task: t.ID}
	sp := newSpace(t)
	r.Msgs = []chat.Msg{{Role: "system", Content: system}, {Role: "user", Content: t.Prompt}}
	start := time.Now()
	tctx, cancel := context.WithTimeout(ctx, m.Timeout)
	defer cancel()

	var seen []string
	used, sent := 0, 0 // tokens in the last exchange, messages in it
	for r.End == "" {
		if r.Turns == maxTurns {
			r.End = Turns
			break
		}
		most := maxTk - r.OutTk
		if m.Ctx > 0 {
			// vLLM refuses a request whose limit doesn't fit, and Ollama
			// drops the start of the conversation to make room
			left := m.Ctx - used - 512 // the estimates below can fall short
			for _, x := range r.Msgs[sent:] {
				left -= len(x.Content)/3 + 8
			}
			if used == 0 {
				left -= 1 << 10 // the tools
			}
			if most = min(most, left); most < 256 {
				r.End = Full
				break
			}
		}
		o := chat.Opts{Model: m.Name, Ctx: m.Ctx, MaxTok: most, Seed: seed, Temp: Temp}
		rep, err := m.Chat(tctx, o, r.Msgs, toolDefs())
		if ctx.Err() != nil {
			return r, ctx.Err()
		}
		if tctx.Err() != nil {
			r.End = Timeout
			break
		}
		if err != nil && !modelsFault.MatchString(err.Error()) {
			return r, err
		}
		r.Turns++
		if err != nil {
			r.End, r.Err = Failed, err.Error()
			break
		}
		used, sent = rep.PromptTk+rep.OutTk, len(r.Msgs)+1
		r.OutTk += rep.OutTk
		r.Msgs = append(r.Msgs, rep.Msg)
		if len(rep.Calls) == 0 {
			if textCall.MatchString(rep.Content) {
				r.AsText++
			}
			r.End = Done
			if rep.Cut {
				r.End = Tokens
			}
			break
		}
		for _, c := range rep.Calls {
			out, err := sp.do(c, &r)
			if err != nil {
				return r, err
			}
			r.Msgs = append(r.Msgs, chat.Msg{Role: "tool", Content: out, CallID: c.ID, Name: c.Name})
			seen = append(seen, key(c, out))
			if r.End == "" && Repeats(seen) {
				r.End, r.LoopOn = Looped, c.Name
			}
		}
		if r.End == "" && r.OutTk >= maxTk {
			r.End = Tokens
		}
	}

	res, err := sp.test()
	if ctx.Err() != nil { // ctrl+c reaches the test's process too
		return r, ctx.Err()
	}
	if err != nil {
		return r, err
	}
	r.Pass = res.Pass
	if t.right {
		// the code passes untouched, so here the model has to look and then say so
		r.Pass = res.Pass && r.looked && r.End == Done
	}
	r.Touched = !maps.Equal(sp.files, t.Files)
	r.Time = time.Since(start)
	return r, nil
}

// modelsFault matches what servers say when a reply can't be read as a tool
// call. Any other error is a crash, a full queue or a bad setup, and
// doesn't count against the model.
var modelsFault = regexp.MustCompile(`(?i)pars(e|ing)|syntax error|unmarshal|invalid character|does not match the expected`)

var textCall = func() *regexp.Regexp {
	var names []string
	for _, t := range tools {
		names = append(names, t.name)
	}
	any := strings.Join(names, "|")
	return regexp.MustCompile(`<tool_call|<function=|"name"\s*:\s*"(` + any + `)"|\b(` + any + `)\s*\(`)
}()

func key(c chat.Call, out string) string {
	var b bytes.Buffer
	if json.Compact(&b, []byte(c.Args)) != nil {
		b.Reset()
		b.WriteString(c.Args)
	}
	return fmt.Sprintf("%s\x00%s\x00%s", c.Name, b.String(), out)
}

// Repeats reports whether the calls end in the same one, or the same pair,
// three times in a row. The keys hold results too, so running the tests
// again after an edit isn't a repeat.
func Repeats(keys []string) bool {
	for _, n := range []int{1, 2} {
		if len(keys) < 3*n {
			continue
		}
		last := keys[len(keys)-3*n:]
		same := true
		for i := n; i < len(last); i++ {
			same = same && last[i] == last[i-n]
		}
		if same {
			return true
		}
	}
	return false
}
