package dag

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

// slowProbes takes a second of fake time for a probe, or as takes says.
type slowProbes struct {
	enginetest.Empty
	takes map[string]time.Duration
	fails map[string]error

	mu        sync.Mutex
	probed    []string
	open      map[string]bool
	together  [][2]string // probes that were under way at once
	now, most int
}

func (e *slowProbes) ProbeService(_ context.Context, name string, _ *config.Service, _ string, _ orchestrator.StartOptions) error {
	e.mu.Lock()
	e.probed = append(e.probed, name)
	for other := range e.open {
		e.together = append(e.together, [2]string{min(name, other), max(name, other)})
	}
	e.open[name] = true
	e.now++
	e.most = max(e.most, e.now)
	e.mu.Unlock()
	takes, ok := e.takes[name]
	if !ok {
		takes = time.Second
	}
	time.Sleep(takes)
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.open, name)
	e.now--
	return e.fails[name]
}

// probeNodes are services, each with the named volumes after its colon.
func probeNodes(services ...string) (out []*node) {
	for _, s := range services {
		name, volumes, _ := strings.Cut(s, ":")
		svc := &config.Service{DeclaredVolumes: map[string]config.VolumeDeclaration{}}
		for v := range strings.SplitSeq(volumes, ",") {
			if v != "" {
				svc.DeclaredVolumes[v] = config.VolumeDeclaration{Name: v}
				svc.Mounts = append(svc.Mounts, json.RawMessage(`{"type":"volume","volume":"`+v+`","target":"/`+v+`"}`))
			}
		}
		out = append(out, &node{name: name, svc: svc})
	}
	return out
}

// Four services are probed at once, and two that mount one volume never are.
func TestProbesRunSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &slowProbes{open: map[string]bool{}}
		nodes := probeNodes("a:data", "b:data,logs", "c:logs", "d", "e", "f", "g", "h")
		start := time.Now()
		if err := probeSpecs(t.Context(), Options{Engine: e, Stack: "stack"}, nodes); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(start); e.most != 4 || len(e.probed) != 8 || took != 3*time.Second {
			t.Fatal(e.most, e.probed, took)
		}
		for _, pair := range [][2]string{{"a", "b"}, {"b", "c"}} {
			if slices.Contains(e.together, pair) {
				t.Error("shared a volume and were probed at once:", pair)
			}
		}
	})
}

// Whichever probe fails first in time, the error is that of the first service
// that fails: one that waits for a volume is still probed, and none after the
// failed one is begun. Those under way are waited for.
func TestProbesReportTheFirstFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b, d := errors.New("b is refused"), errors.New("d is refused")
		e := &slowProbes{open: map[string]bool{}, fails: map[string]error{"b": b, "d": d},
			takes: map[string]time.Duration{"a": 5 * time.Second, "c": 9 * time.Second}}
		nodes := probeNodes("a:data", "b:data", "c", "d", "e", "f", "g")
		start := time.Now()
		err := probeSpecs(t.Context(), Options{Engine: e, Stack: "stack"}, nodes)
		if !errors.Is(err, b) || errors.Is(err, d) || !strings.Contains(err.Error(), `service "b"`) || time.Since(start) != 9*time.Second {
			t.Fatal(err, time.Since(start))
		}
		if slices.Contains(e.probed, "g") || !slices.Contains(e.probed, "b") || len(e.open) != 0 {
			t.Fatal(e.probed, e.open)
		}
	})
}

// A cancel begins no other probe and is reported.
func TestCancelledProbes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		e := &slowProbes{open: map[string]bool{}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Millisecond, cancel)
		err := probeSpecs(ctx, Options{Engine: e, Stack: "stack"}, probeNodes("a", "b", "c", "d", "e", "f"))
		if !errors.Is(err, context.Canceled) || len(e.probed) != 4 || len(e.open) != 0 {
			t.Fatal(err, e.probed)
		}
	})
}
