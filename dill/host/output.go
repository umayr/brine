package host

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

// How much of a failed container's output is kept.
const (
	outputLines      = 20
	outputBytes      = 4 << 10
	outputReadBytes  = 64 << 10
	outputContainers = 3
	outputTimeout    = 3 * time.Second
)

// FailedOutput is the last lines of a container that a request found failed.
// Unavailable means that they could not be read, or not be made safe to show,
// which is not the same as none.
type FailedOutput struct {
	Resource    Resource
	Lines       []string
	Unavailable bool
}

// FailedOutput is what the containers that failed in a request last wrote, read
// before any of them was removed: 20 lines and 4 KB of each, without the values
// Dill knows, as in every Detail. An app can print others, so it is for those
// who may read the stack's logs. It is in no record, event or error: it is kept
// in memory, for the last request of each stack, until the stack's next one
// changes something or this Host is gone. There is none then.
func (h *Host) FailedOutput(requestID string) []FailedOutput { return h.written.of(requestID) }

type writtenOutput struct {
	mu sync.Mutex
	by map[string]writtenBy // stack to its last request's
}

type writtenBy struct {
	request string
	output  []FailedOutput
}

func (w *writtenOutput) keep(stack, request string, output []FailedOutput) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(output) == 0 {
		delete(w.by, stack)
		return
	}
	if w.by == nil {
		w.by = map[string]writtenBy{}
	}
	w.by[stack] = writtenBy{request, output}
}

func (w *writtenOutput) of(request string) []FailedOutput {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, by := range w.by {
		if by.request == request {
			return slices.Clone(by.output)
		}
	}
	return nil
}

// lastWords reads, while the container is still there, how it ended, for the
// step it is in, and what it last wrote. cause is what is known already.
func (a *applyRun) lastWords(ctx context.Context, engine orchestrator.Engine, id string, cause Reason) {
	var res Resource
	a.with(func() {
		it := a.byKey[key(Container, a.known[id])]
		if it == nil {
			it = a.byKey[key(JobRun, a.jobIDs[id])]
		}
		if it == nil || a.heard[id] || len(a.heard) == outputContainers {
			return
		}
		if a.heard == nil {
			a.heard = map[string]bool{}
		}
		a.heard[id], res = true, it.res.Resource
	})
	if res.Name == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), outputTimeout)
	defer cancel()
	var exitCode *int
	// One that is starting again has the code it last ended with.
	if state, err := engine.InspectJob(ctx, id); err == nil && (state.Exited || state.ExitCode != 0) {
		cause, exitCode = ReasonExited, &state.ExitCode
		if state.OutOfMemory {
			cause = ReasonOutOfMemory
		}
	}
	values, whole := a.secretValues()
	var tail tailWriter
	if whole {
		whole = engine.Logs(ctx, id, orchestrator.LogOptions{Tail: outputLines}, &tail) == nil
	}
	out := failedOutput(res, tail.data, tail.cut, values, whole)
	a.with(func() {
		a.did.why(res, cause, exitCode)
		a.wrote = append(a.wrote, out)
	})
}

// failedOutput is the end of what something that failed printed, as it may be
// shown. cut says that there was more before data, and whole that it was read
// and every value to remove is known.
func failedOutput(res Resource, data []byte, cut bool, values []string, whole bool) FailedOutput {
	text := plainText(data)
	if whole && cut {
		// Half a value would not be found: the line that lost its start goes.
		_, text, whole = strings.Cut(text, "\n")
	}
	out := FailedOutput{Resource: res, Unavailable: !whole}
	if whole {
		out.Lines = lastLines(config.Redact(text, values), outputLines, outputBytes)
	}
	return out
}

// allOverdue is overdue for every container still waited for, as the engine of
// a deployment without rollback has been closed by then.
func (a *applyRun) allOverdue(ctx context.Context) {
	var ids []string
	a.with(func() {
		for id := range a.known {
			if it := a.itemOf(id); it != nil {
				if now := a.did.in(it.res.Resource); now == StepWaiting || now == StepHealth {
					ids = append(ids, id)
				}
			}
		}
	})
	if len(ids) == 0 {
		return
	}
	c, cancel := context.WithTimeout(ctx, outputTimeout)
	defer cancel()
	engine, err := a.h.connect(c)
	if err != nil {
		return
	}
	defer engine.Close()
	slices.Sort(ids)
	for _, id := range ids {
		a.overdue(ctx, engine, id)
	}
}

// secretValues are the values that must not leave in output: those of every
// Detail, and what the stack's secret files hold. It reports false when a file
// cannot be read, since its value could then not be found in the output.
func (a *applyRun) secretValues() ([]string, bool) {
	held := map[string]string{}
	for _, need := range secretfiles.Requirements(a.ev.cfg) {
		data, _, err := a.h.secrets.Read(a.stack, need.Name, need.Grant)
		if err != nil {
			return nil, false
		}
		held[need.Name] = string(data)
	}
	values := append(config.KnownValues(held, nil), a.ev.values...)
	// One that contains another goes whole.
	slices.SortStableFunc(values, func(a, b string) int { return len(b) - len(a) })
	return values, true
}

// tailWriter keeps the end of what is written to it: limit bytes, or
// outputReadBytes without one.
type tailWriter struct {
	data  []byte
	limit int
	cut   bool
}

func (w *tailWriter) Write(p []byte) (int, error) {
	limit := cmp.Or(w.limit, outputReadBytes)
	if w.data = append(w.data, p...); len(w.data) > limit {
		// Not copied: a long log would be copied whole at each write.
		w.data, w.cut = w.data[len(w.data)-limit:], true
	}
	return len(p), nil
}

var terminalCodes = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// plainText is output without terminal codes or other control characters, its
// lines ended by "\n".
func plainText(data []byte) string {
	text := strings.ToValidUTF8(terminalCodes.ReplaceAllString(string(data), ""), "�")
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(text)
	return strings.Map(func(r rune) rune {
		if r != '\t' && r != '\n' && unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

// lastLines are the last lines of text that are not empty, size bytes of them at
// most.
func lastLines(text string, lines, size int) []string {
	text = strings.TrimRight(text, "\n")
	if over := len(text) - size; over > 0 {
		text = "…" + strings.ToValidUTF8(text[over:], "")
	}
	out := strings.FieldsFunc(text, func(r rune) bool { return r == '\n' })
	return out[max(0, len(out)-lines):]
}

// PlainLines are the last lines of a container's output, size bytes of them at
// most, without terminal codes or other control characters.
func PlainLines(data []byte, size int) []string { return lastLines(plainText(data), len(data), size) }
