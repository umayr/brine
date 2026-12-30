package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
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
	stops    deploys.Stops
	deployed time.Time
	fails    error
	held     bool
	looks    int
	log      []string
	before   map[string][]string // by stack ID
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
func (f *fakeKeeping) Stops(*store.Stack) deploys.Stops                     { return f.stops }
func (f *fakeKeeping) Before(stackID string) ([]string, error)              { return f.before[stackID], nil }
func (f *fakeKeeping) Request(_ context.Context, st *store.Stack, action hostdeploy.Action, services []string, alone bool) error {
	// What has lost its network is sent without what it depends on.
	if alone {
		action += " alone"
	}
	if len(f.before) > 0 {
		f.log = append(f.log, string(action)+" "+st.Name+" "+strings.Join(services, ","))
		return f.fails
	}
	f.log = append(f.log, string(action)+" "+strings.Join(services, ","))
	return f.fails
}

// runs takes a sample every 5 seconds for d, and returns what was done, each
// with the minute it was done in.
func (f *fakeKeeping) runs(d time.Duration, s keptSample) []string {
	f.t.Helper()
	s.stack, s.res, s.target = &store.Stack{ID: "app", Name: "app"}, webhooks.Resource{ID: "st"}, webhooks.Resource{ID: "here"}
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
	t.Parallel()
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
	// Then every 15 minutes.
	f.looks = 0
	f.want(f.runs(time.Hour, appUp))
	if f.looks != 4 {
		t.Errorf("looked %d times in an hour at an app that runs", f.looks)
	}
}

func TestKeeperBacksOffFromStartsThatFail(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.waiting, f.state, f.fails = []string{"web"}, agentapi.StorageState_STORAGE_STATE_PRESENT, errors.New("no")
	f.want(f.runs(12*time.Hour, appDown), "0 start web", "1 start web", "6 start web", "10 storage_late start_failed", "21 start web", "81 start web")
}

func TestKeeperStartsNothingItMayNot(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]struct {
		change func(*fakeKeeping)
		want   []string
	}{
		"nothing was held back":     {func(f *fakeKeeping) { f.waiting = nil }, nil},
		"the host cannot tell":      {func(f *fakeKeeping) { f.lookErr = errors.New("gone") }, nil},
		"a request is open":         {func(f *fakeKeeping) { f.held = true }, nil},
		"a person stopped it":       {func(f *fakeKeeping) { f.may = deploys.ErrStoppedByPerson }, nil},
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
	t.Parallel()
	f := newFakeKeeping(t)
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(time.Minute, appUp))
	f.state = agentapi.StorageState_STORAGE_STATE_MISSING
	f.want(f.runs(20*time.Minute, appUp), "14 storage_late gone")
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(5*time.Minute, appUp), "4 storage_back")
}

func TestKeeperBringsBackWhatLostTheNetworkItShares(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	down := keptSample{lost: []string{"dl", "idx"}}
	// Seen twice, so not at what is still at them.
	f.want(f.runs(5*time.Second, down))
	f.want(f.runs(5*time.Second, down), "0 start alone dl,idx")
	f.want(f.runs(5*time.Second, appWell))
	f.want(f.runs(2*time.Hour, appWell))
	if f.kept != (webhooks.KeptApp{}) {
		t.Error("tries kept after an hour of calm:", f.kept)
	}
	// One that runs without its network is restarted, and with it what is down.
	f.want(f.runs(time.Minute, keptSample{stale: []string{"dl"}, lost: []string{"idx"}}), "0 restart alone idx,dl")
	f.want(f.runs(time.Minute, appWell))
}

func TestKeeperBacksOffFromSharersThatDoNotComeBack(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.fails = errors.New("no")
	f.want(f.runs(12*time.Hour, keptSample{lost: []string{"dl"}}), "0 start alone dl", "1 start alone dl", "6 start alone dl", "21 start alone dl", "81 start alone dl")
}

func TestKeeperBringsBackNothingItMayNot(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*fakeKeeping){
		"a request is open":     func(f *fakeKeeping) { f.held = true },
		"a person stopped it":   func(f *fakeKeeping) { f.may = deploys.ErrStoppedByPerson },
		"an outcome is unknown": func(f *fakeKeeping) { f.may = errors.New("unknown") },
		"the setting is off":    func(f *fakeKeeping) { f.set.StartHeld = false },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeKeeping(t)
			change(f)
			f.want(f.runs(time.Hour, keptSample{lost: []string{"dl"}, stale: []string{"idx"}}))
		})
	}
}

// What stays cut off, here as the setting is off, holds up nothing else.
func TestKeeperStillRestartsTheUnhealthyBesideWhatStaysCutOff(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.set.StartHeld, f.set.Restart = false, true
	got := f.runs(10*time.Minute, keptSample{stale: []string{"dl"}, unhealthy: []string{"web"}})
	f.want(got, "5 restart web")
}

// Its storage went since the last look, which can be a while ago.
func TestKeeperLooksAtTheStorageOfAnAppThatTurnsUnhealthy(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.set.Restart, f.state = true, agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(time.Minute, appUp))
	f.state = agentapi.StorageState_STORAGE_STATE_MISSING
	f.want(f.runs(10*time.Minute, keptSample{unhealthy: []string{"web"}, up: []string{"web"}}), "0 storage_late gone")
}

func TestKeeperBacksOffFromAHostThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.lookErr = errors.New("gone")
	f.runs(time.Hour, appDown)
	if f.looks != 14 {
		t.Errorf("looked %d times in an hour", f.looks)
	}
}

func TestKeeperRestartsTheUnhealthy(t *testing.T) {
	t.Parallel()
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

// A restart that was not sent, as others ran, is tried again at once and does
// not wait as one that failed does.
func TestKeeperTriesARestartItDidNotSendAgain(t *testing.T) {
	f := newFakeKeeping(t)
	f.set.Restart = true
	f.want(f.runs(6*time.Minute, appIll), "5 restart web")
	f.k.requests = keepRequests
	f.want(f.runs(20*time.Minute, appIll))
	f.k.requests = 0
	f.want(f.runs(time.Minute, appIll), "0 restart web")
}

func TestKeeperRestartsNothingItMayNot(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*fakeKeeping){
		"a request is open":   func(f *fakeKeeping) { f.held = true },
		"it may not":          func(f *fakeKeeping) { f.may = deploys.ErrStoppedByPerson },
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

// pair samples db and app, which waits its turn behind db, every 5 seconds for
// d, and returns the second each was started at. ready says whether db is well
// once it was started.
func (f *fakeKeeping) pair(d time.Duration, ready bool, dbStorage []string) []string {
	f.t.Helper()
	f.before = map[string][]string{"app": {"db"}}
	start, out, started := f.at, []string{}, false
	for f.at.Before(start.Add(d)) {
		var samples []keptSample
		for _, name := range []string{"app", "db"} {
			s := keptSample{stack: &store.Stack{ID: store.StackID(name), Name: name}, res: webhooks.Resource{ID: name}, target: webhooks.Resource{ID: name}, down: []string{"web"}, held: func() bool { return false }}
			if name == "db" {
				s.down = dbStorage
				if started && ready {
					s.down, s.ready = nil, true
				}
			}
			samples = append(samples, s)
		}
		f.waiting = []string{"web"}
		f.log = nil
		for _, s := range samples {
			f.k.sample(s.target.ID, []keptSample{s})
			f.k.workers.Wait()
		}
		for _, did := range f.log {
			if strings.HasPrefix(did, "start ") {
				out = append(out, fmt.Sprintf("%d %s", int(f.at.Sub(start).Seconds()), strings.Fields(did)[1]))
				started = started || strings.Fields(did)[1] == "db"
			}
		}
		f.at = f.at.Add(5 * time.Second)
	}
	return out
}

func TestKeeperStartsInTheOrderOfAGroup(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		ready   bool
		storage []string
		want    []string
	}{
		"after the first is healthy":           {true, []string{"web"}, []string{"0 db", "30 app"}},
		"after two minutes of the first":       {false, []string{"web"}, []string{"0 db", "120 app"}},
		"when the first cannot be started":     {false, nil, []string{"120 app"}},
		"never held back by one that is ready": {true, nil, []string{"0 app"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeKeeping(t)
			f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
			dbReady := name == "never held back by one that is ready"
			if dbReady {
				f.k.sample("db", []keptSample{{stack: &store.Stack{ID: "db", Name: "db"}, res: webhooks.Resource{ID: "db"}, target: webhooks.Resource{ID: "db"}, ready: true, held: func() bool { return false }}})
				f.k.workers.Wait()
			}
			got := f.pair(3*time.Minute, c.ready && !dbReady, c.storage)
			// A start of an app whose storage is there is sent once, as the
			// sample that follows finds it running.
			seen := map[string]bool{}
			var first []string
			for _, s := range got {
				if app := strings.Fields(s)[1]; !seen[app] {
					seen[app] = true
					first = append(first, s)
				}
			}
			f.want(first, c.want...)
		})
	}
}

// stopsOf is what a stop of the services named, or of the stack, leaves stopped.
func stopsOf(t *testing.T, services ...string) deploys.Stops {
	t.Helper()
	req, err := protojson.Marshal(&agentapi.DeployRequest{Services: services})
	testutil.OK(t, err)
	rec := hosttest.Record("local", hostdeploy.ActionStop, hostdeploy.OutcomeSucceeded, "workspace", "", time.Minute, "")
	rec.Request = req
	return deploys.StateFrom([]*hostdeploy.Record{rec}, "local", time.Hour).Stops
}

// A service a person stopped is not waited for, told of or started, and the
// others are.
func TestKeeperGoesOnBesideAStoppedService(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.stops = stopsOf(t, "db")
	f.waiting = []string{"db", "web"}
	f.want(f.runs(12*time.Minute, appDown), "10 storage_late missing")
	if waits, _ := f.k.waiting("here", "st"); !slices.Equal(waits, []string{"web"}) {
		t.Error("waiting", waits)
	}
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(5*time.Second, appDown), "0 start web")
	// The stopped one is down all along, and the storage is back all the same.
	f.waiting = nil
	f.want(f.runs(time.Minute, keptSample{down: []string{"db"}, up: []string{"web"}}), "0 storage_back")
}

// Only the stopped one waits: nothing is sent or told.
func TestKeeperLeavesAStoppedServiceThatWaits(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.stops, f.waiting = stopsOf(t, "db"), []string{"db"}
	f.want(f.runs(time.Hour, appDown))
	f.state = agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(time.Hour, appDown))
}

// What shares the network of a stopped service could not start or restart
// without it.
func TestKeeperLeavesWhatSharesAStoppedNetwork(t *testing.T) {
	t.Parallel()
	owners := map[string]string{"web": "db"}
	f := newFakeKeeping(t)
	f.stops, f.waiting, f.state = stopsOf(t, "db"), []string{"web"}, agentapi.StorageState_STORAGE_STATE_PRESENT
	f.want(f.runs(time.Hour, keptSample{down: []string{"db", "web"}, owners: owners}))
	f = newFakeKeeping(t)
	f.stops, f.set.Restart = stopsOf(t, "db"), true
	f.want(f.runs(time.Hour, keptSample{unhealthy: []string{"web"}, owners: owners}))
	if f.kept != (webhooks.KeptApp{}) {
		t.Error("counted", f.kept)
	}
}

// A stack that is stopped as a whole shows what waits, as before, and nothing is
// done with it.
func TestKeeperAndAStoppedStack(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.stops, f.may, f.waiting = stopsOf(t), deploys.ErrStoppedByPerson, []string{"web"}
	f.want(f.runs(time.Hour, appDown))
	if waits, _ := f.k.waiting("here", "st"); !slices.Equal(waits, []string{"web"}) {
		t.Error("waiting", waits)
	}
}

// Stopping the service that was waited for does not bring its storage back.
func TestKeeperDoesNotCallStorageBackForAStop(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.waiting = []string{"web"}
	f.want(f.runs(11*time.Minute, keptSample{down: []string{"web"}}), "10 storage_late missing")
	f.stops = stopsOf(t, "web")
	f.want(f.runs(time.Hour, keptSample{down: []string{"web"}}))
}

// A job in the way is no try that failed: the restart is asked for again a
// minute later, for as long as it takes, and counts as the first once sent.
func TestKeeperCountsNoRestartAJobIsInTheWayOf(t *testing.T) {
	t.Parallel()
	f := newFakeKeeping(t)
	f.set.Restart = true
	f.fails = &hostdeploy.JobsError{Runs: []hostdeploy.HeldRun{{ID: heldRunID, Job: "backup"}}}
	f.want(f.runs(8*time.Minute, appIll), "5 restart web", "6 restart web", "7 restart web")
	if f.kept.Restarts != 0 || f.kept.Spent != "" {
		t.Fatalf("%+v", f.kept)
	}
	f.fails = nil
	f.want(f.runs(5*time.Minute, appIll), "0 restart web")
	if f.kept.Restarts != 1 {
		t.Fatalf("%+v", f.kept)
	}
}
