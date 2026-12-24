package ui

import (
	"fmt"
	"time"

	"github.com/eladser/mtop/internal/proxy"
)

// agentFor adds up what the proxy saw of agents on row i. A model can go
// by more than one name, the latest one says whether it's looping.
func agentFor(all map[string]proxy.Agent, match func(string) int, i int) proxy.Agent {
	var sum proxy.Agent
	for name, a := range all {
		if match(name) != i {
			continue
		}
		if a.When.After(sum.When) {
			sum.Loop, sum.Times, sum.When = a.Loop, a.Times, a.When
		}
		sum.Calls += a.Calls
		sum.Bad += a.Bad
		sum.Loops += a.Loops
	}
	return sum
}

// agentLine is the selected row's tool call record under the models table,
// empty until an agent has made one.
func (a *App) agentLine(lineW int) string {
	if a.sel >= len(a.rows) {
		return ""
	}
	s := agentFor(a.agents, a.matchRow, a.sel)
	if s.Calls == 0 {
		return ""
	}
	// rounded down, 100% means all of them
	t := fmt.Sprintf("tools %d%% valid", (s.Calls-s.Bad)*100/s.Calls)
	switch s.Loops {
	case 0:
	case 1:
		t += " · 1 loop"
	default:
		t += fmt.Sprintf(" · %d loops", s.Loops)
	}
	return "  " + trunc(t, lineW-2)
}

// notifyLoops fires once for every loop an agent gets into, but no more
// than once a minute for a model.
func (a *App) notifyLoops() {
	for name, g := range a.agents {
		if a.notify != nil && g.Loops > a.loopsSeen[name] && g.Loop != "" && a.clock().Sub(a.loopNoted[name]) >= time.Minute {
			a.notify(clean(fmt.Sprintf("agent on %s keeps repeating %s", name, trunc(g.Loop, 60))))
			a.loopNoted[name] = a.clock()
		}
		a.loopsSeen[name] = g.Loops
	}
}
