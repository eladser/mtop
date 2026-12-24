package gpu

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const nvBase = "name,utilization.gpu,memory.used,memory.total,temperature.gpu,power.draw"

// Newer drivers call the throttle fields clocks_event_reasons, older ones
// clocks_throttle_reasons (the alias). An unknown field fails the whole
// query with exit 2, so the last rung drops them and the pane still works.
var nvQueries = []string{
	nvBase + ",clocks_event_reasons.hw_thermal_slowdown,clocks_event_reasons.hw_power_brake_slowdown,clocks_event_reasons.hw_slowdown",
	nvBase + ",clocks_throttle_reasons.hw_thermal_slowdown,clocks_throttle_reasons.hw_power_brake_slowdown,clocks_throttle_reasons.hw_slowdown",
	nvBase,
}

// errFieldRejected is nvidia-smi's exit 2: the driver doesn't know a
// queried field.
var errFieldRejected = errors.New("nvidia-smi: field rejected")

// runSMI is swapped out in tests.
var runSMI = func(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 2 {
		return nil, errFieldRejected
	}
	return out, err
}

// smiLadder remembers which query the driver accepted so later polls
// don't retry the ones that failed.
type smiLadder struct {
	mu      sync.Mutex
	decided bool
	step    int
}

func readNvidia(l *smiLadder, path string) ([]Stats, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	first, last := 0, len(nvQueries)-1
	if l.decided {
		first, last = l.step, l.step
	}
	var err error
	for i := first; i <= last; i++ {
		var out []byte
		out, err = runSMI(path, "--query-gpu="+nvQueries[i], "--format=csv,noheader,nounits")
		if err == nil {
			l.decided, l.step = true, i
			return parse(string(out)), nil
		}
		// a timeout or crash says nothing about the fields, so don't
		// settle on a lower rung because of it
		if !errors.Is(err, errFieldRejected) {
			return nil, err
		}
	}
	return nil, err
}

// Driver is the NVIDIA driver version, empty on other cards.
func (r *Reader) Driver() string {
	if r.nvidia == "" {
		return ""
	}
	out, err := runSMI(r.nvidia, "--query-gpu=driver_version", "--format=csv,noheader")
	if err != nil {
		return ""
	}
	v, _, _ := strings.Cut(string(out), "\n") // the same line for every card
	return strings.TrimSpace(v)
}

// parseReason reads one clocks_event_reasons field: "Active" is set,
// "Not Active", "[N/A]" and "[Not Supported]" are clear.
func parseReason(s string) bool {
	return strings.TrimSpace(s) == "Active"
}
