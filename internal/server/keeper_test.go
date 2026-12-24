package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
	"github.com/umayr/brine/internal/webhooks"
)

// fakeKeeping is a host with one app, and a clock.
type fakeKeeping struct {
	t        *testing.T
	k        *keeper
	at       time.Time
	set      webhooks.Reliability
	kept     webhooks.KeptApp
	state    agentapi.StorageState
	waiting  []string
	lookErr  error
	may      error
	deployed time.Time
	fails    error
	held     bool
	looks    int
	log      []string
}

func newFakeKeeping(t *testing.T) *fakeKeeping {
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	f := &fakeKeeping{t: t, at: time.Unix(1_800_000_000, 0), state: agentapi.StorageState_STORAGE_STATE_MISSING,
		set: webhooks.Reliability{StartHeld: true, AlertMinutes: 10, Minutes: 5, Tries: 3}}
	f.k = newKeeper(ctx, f)
	f.k.now = func() time.Time { return f.at }
	return f
}

func (f *fakeKeeping) Settings(context.Context, string) (webhooks.Reliability, error) {
	return f.set, nil
}
func (f *fakeKeeping) Kept(context.Context, string, string) (webhooks.KeptApp, error) {
	return f.kept, nil
}
func (f *fakeKeeping) Keep(_ context.Context, _, _ webhooks.Resource, k webhooks.KeptApp, told, reason string, _ []string) error {
	f.kept = k
	if told != "" {
		f.log = append(f.log, strings.TrimSpace(strings.TrimPrefix(told, "stack.")+" "+reason))
	}
	return nil
}
func (f *fakeKeeping) Storage(context.Context, *store.Stack) (*agentapi.CheckStorageResponse, error) {
	f.looks++
	if f.lookErr != nil {
		return nil, f.lookErr
	}
	return &agentapi.CheckStorageResponse{Waiting: f.waiting, Storage: []*agentapi.HeldStorage{{Services: []string{"db", "web"}, State: f.state}}}, nil
}
func (f *fakeKeeping) May(context.Context, *store.Stack) (time.Time, error) { return f.deployed, f.may }
func (f *fakeKeeping) Request(_ context.Context, _ *store.Stack, action string, services []string) error {
	f.log = append(f.log, action+" "+strings.Join(services, ","))
	return f.fails
}

// runs takes a sample every 5 seconds for d, and returns what was done, each
// with the minute it was done in.
func (f *fakeKeeping) runs(d time.Duration, s keptSample) []string {
	f.t.Helper()
	s.stack, s.res, s.target = &store.Stack{Name: "app"}, webhooks.Resource{ID: "st"}, webhooks.Resource{ID: "here"}
	s.held = func() bool { return f.held }
	start, out := f.at, []string{}
	for f.at.Before(start.Add(d)) {
		f.log = nil
		f.k.sample("here", []keptSample{s})
		f.k.workers.Wait()
		for _, did := range f.log {
			out = append(out, fmt.Sprintf("%d %s", int(f.at.Sub(start).Minutes()), did))
		}
		f.at = f.at.Add(5 * time.Second)
	}
	return out
}

func (f *fakeKeeping) want(got []string, want ...string) {
	f.t.Helper()
	if !slices.Equal(got, want) {
		f.t.Errorf("did %q, want %q", got, want)
	}
}

var (
	appDown = keptSample{down: []string{"db", "web"}}
	appUp   = keptSample{up: []string{"db", "web"}}
	appIll  = keptSample{unhealthy: []string{"web"}}
	appWell = keptSample{}
)

func TestKeeperStartsWhatWaitedOnceItsStorageIsBack(t *testing.T) {
	f := newFakeKeeping(t)
	f.waiting = []string{"db", "web"}
	f.want(f.runs(9*time.Minute, appDown))
	if f.looks != 18 {
		t.Errorf("looked %d times in 9 minutes, not every 30 seconds", f.looks)
	}
	if waits, since := f.k.waiting("here", "st"); !slices.Equal(waits, f.waiting) || since.IsZero() {
		t.Error("waiting", waits, since)
	}
	// Told once.
	f.want(f.runs(30*time.Minute, appDown), "1 storage_late missing")
	f.state = agentapi.StorageState_STORAGE_STATE_UNREADABLE
	f.want(f.runs(time.Minute, appDown), "0 storage_late unreadable")
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(5*time.Second, appDown), "0 start db,web")
	f.waiting = nil
	f.want(f.runs(time.Minute, appUp), "0 storage_back")
	if waits, _ := f.k.waiting("here", "st"); waits != nil || f.kept != (webhooks.KeptApp{}) {
		t.Error("left", waits, f.kept)
	}
	// Then every 5 minutes.
	f.looks = 0
	f.want(f.runs(time.Hour, appUp))
	if f.looks != 12 {
		t.Errorf("looked %d times in an hour at an app that runs", f.looks)
	}
}

func TestKeeperBacksOffFromStartsThatFail(t *testing.T) {
	f := newFakeKeeping(t)
	f.waiting, f.state, f.fails = []string{"web"}, agentapi.StorageState_STORAGE_STATE_PRESENT, errors.New("no")
	f.want(f.runs(12*time.Hour, appDown), "0 start web", "1 start web", "6 start web", "10 storage_late start_failed", "21 start web", "81 start web")
}

func TestKeeperStartsNothingItMayNot(t *testing.T) {
	for name, set := range map[string]struct {
		change func(*fakeKeeping)
		want   []string
	}{
		"nothing was held back":     {func(f *fakeKeeping) { f.waiting = nil }, nil},
		"the host cannot tell":      {func(f *fakeKeeping) { f.lookErr = errors.New("gone") }, nil},
		"a request is open":         {func(f *fakeKeeping) { f.held = true }, nil},
		"a person stopped it":       {func(f *fakeKeeping) { f.may = web.ErrStoppedByPerson }, nil},
		"an outcome is unknown":     {func(f *fakeKeeping) { f.may = errors.New("unknown") }, []string{"10 storage_late held"}},
		"the setting is off":        {func(f *fakeKeeping) { f.set.StartHeld = false }, []string{"10 storage_late starts_off"}},
		"the storage is unreadable": {func(f *fakeKeeping) { f.state = agentapi.StorageState_STORAGE_STATE_UNREADABLE }, []string{"10 storage_late unreadable"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeKeeping(t)
			f.waiting, f.state = []string{"db", "web"}, agentapi.StorageState_STORAGE_STATE_PRESENT
			set.change(f)
			f.want(f.runs(time.Hour, appDown), set.want...)
		})
	}
}

func TestKeeperTellsOfStorageThatGoesAndStopsNothing(t *testing.T) {
	f := newFakeKeeping(t)
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(time.Minute, appUp))
	f.state = agentapi.StorageState_STORAGE_STATE_MISSING
	f.want(f.runs(20*time.Minute, appUp), "4 storage_late gone")
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(5*time.Minute, appUp), "4 storage_back")
}

func TestKeeperBacksOffFromAHostThatDoesNotAnswer(t *testing.T) {
	f := newFakeKeeping(t)
	f.lookErr = errors.New("gone")
	f.runs(time.Hour, appDown)
	if f.looks != 14 {
		t.Errorf("looked %d times in an hour", f.looks)
	}
}

func TestKeeperRestartsTheUnhealthy(t *testing.T) {
	f := newFakeKeeping(t)
	f.want(f.runs(12*time.Hour, appIll)) // off by default
	f = newFakeKeeping(t)
	f.set.Restart = true
	f.want(f.runs(12*time.Hour, appIll), "5 restart web", "20 restart web", "80 restart web", "85 restarts_spent")
	// Healthy for a while is not enough to begin again.
	f.want(f.runs(59*time.Minute, appWell))
	f.want(f.runs(time.Hour, appIll))
	f.want(f.runs(61*time.Minute, appWell))
	f.want(f.runs(10*time.Minute, appIll), "5 restart web")
	// Nor is a Brine that starts again.
	k := newKeeper(f.k.ctx, f)
	k.now, f.k = f.k.now, k
	f.want(f.runs(15*time.Minute, appIll), "10 restart web")
	// A deploy does begin again.
	f.deployed = f.at
	f.want(f.runs(16*time.Minute, appIll), "0 restart web", "15 restart web")
}

func TestKeeperRestartsNothingItMayNot(t *testing.T) {
	for name, change := range map[string]func(*fakeKeeping){
		"a request is open":   func(f *fakeKeeping) { f.held = true },
		"it may not":          func(f *fakeKeeping) { f.may = web.ErrStoppedByPerson },
		"the setting is off":  func(f *fakeKeeping) { f.set.Restart = false },
		"its storage is gone": func(f *fakeKeeping) { f.runs(time.Minute, appUp) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeKeeping(t)
			f.set.Restart = true
			change(f)
			if got := f.runs(time.Hour, keptSample{unhealthy: []string{"web"}, up: []string{"web"}}); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "restart") }) {
				t.Error(got)
			}
		})
	}
	// What cannot be judged, a host that is gone and a request in between each
	// start the time again.
	f := newFakeKeeping(t)
	f.set.Restart = true
	for range 5 {
		f.want(f.runs(4*time.Minute, appIll))
		f.want(f.runs(5*time.Second, keptSample{unknown: true}))
		f.want(f.runs(4*time.Minute, appIll))
		f.k.forget("here")
		f.want(f.runs(4*time.Minute, appIll))
		f.held = true
		f.want(f.runs(5*time.Second, appIll))
		f.held = false
	}
}
