package webhooks

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

var (
	appStack  = Resource{ID: "st_media", Name: "media", Kind: "stack"}
	appTarget = Resource{ID: "local", Name: "Local", Kind: "docker"}
)

type appRig struct {
	t    *testing.T
	s    *Service
	f    *fakeReceiver
	now  *time.Time
	held bool
}

func newAppRig(t *testing.T) *appRig {
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example/topic"})
	return &appRig{t: t, s: s, f: f, now: now}
}

// sample takes one read after d, and returns what was sent because of it.
func (r *appRig) sample(d time.Duration, a AppSample) string {
	r.t.Helper()
	*r.now = r.now.Add(d)
	a.Stack = appStack
	a.Held = func() bool { return r.held }
	if err := r.s.WatchApps(context.Background(), appTarget, []AppSample{a}); err != nil {
		r.t.Fatal(err)
	}
	return r.sent()
}

// sent is what goes out for what waits, without moving the rig's clock.
func (r *appRig) sent() string {
	r.t.Helper()
	at := *r.now
	*r.now = at.Add(alertWindow + time.Second)
	defer func() { *r.now = at }()
	before := len(r.f.got)
	if _, err := r.s.sendDue(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, got := range r.f.got[before:] {
		out = append(out, got.body)
	}
	return strings.Join(out, "\n")
}

func (r *appRig) want(got, want string) {
	r.t.Helper()
	if want == "" && got != "" || !strings.Contains(got, want) {
		r.t.Fatalf("sent %q, want %q", got, want)
	}
}

// A destination saved before there was such a kind keeps its choices.
func TestBrokenAppIsToldOnlyToThoseWhoChoseIt(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example/topic", Kinds: []string{"deploy_failed"}})
	r := &appRig{t: t, s: s, f: f, now: now}
	r.sample(0, broken)
	r.want(r.sample(2*time.Minute, broken), "")
}

var (
	broken = AppSample{Broken: map[string]string{"web": "crashed", "db": "crashed"}}
	fine   = AppSample{Running: []string{"web", "db"}}
)

const minute = time.Minute

func TestBrokenAppIsToldAfterTwoMinutesAndOnce(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	r.want(r.sample(0, broken), "")
	r.want(r.sample(119*time.Second, broken), "")
	r.want(r.sample(time.Second, broken), "media on Local: db and web crashed. Open the stack.")
	r.want(r.sample(time.Hour, broken), "")
	// One service well again is nothing to say, and breaking again is the
	// same trouble.
	r.want(r.sample(minute, AppSample{Broken: map[string]string{"web": "crashed"}, Running: []string{"db"}}), "")
	r.want(r.sample(10*minute, broken), "")
	r.want(r.sample(10*minute, broken), "")
	// Another service is new trouble.
	more := AppSample{Broken: map[string]string{"web": "crashed", "db": "crashed", "cache": "crashed"}}
	r.want(r.sample(minute, more), "")
	r.want(r.sample(2*minute, more), "cache, db and web crashed.")
}

func TestBrokenAppIsFineAfterFiveCalmMinutes(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	r.sample(0, broken)
	r.sample(2*minute, broken)
	// Flapping: well for less than five minutes is never told.
	for range 5 {
		r.want(r.sample(minute, fine), "")
		r.want(r.sample(4*minute, fine), "")
		r.want(r.sample(minute, broken), "")
		r.want(r.sample(3*minute, broken), "")
	}
	// Unknown is not fixed.
	r.want(r.sample(minute, fine), "")
	r.want(r.sample(10*minute, AppSample{Unknown: true, Running: []string{"web", "db"}}), "")
	r.want(r.sample(minute, fine), "")
	r.want(r.sample(5*minute, fine), "media on Local: fine again.")
	// And it can break again.
	r.sample(minute, broken)
	r.want(r.sample(2*minute, broken), "db and web crashed.")
}

func TestBrokenAppThatIsStoppedIsNotCalledFine(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	r.sample(0, broken)
	r.sample(2*minute, broken)
	r.want(r.sample(minute, AppSample{Running: []string{"db"}}), "")
	r.want(r.sample(5*minute, AppSample{Running: []string{"db"}}), "")
	// It is forgotten, so breaking again is told.
	r.sample(minute, broken)
	r.want(r.sample(2*minute, broken), "db and web crashed.")
	// A stack that is gone from the target is forgotten too.
	ctx := context.Background()
	for _, d := range []time.Duration{minute, 5 * minute} {
		*r.now = r.now.Add(d)
		testutil.OK(t, r.s.WatchApps(ctx, appTarget, nil))
		r.want(r.sent(), "")
	}
	var rows int
	if err := r.s.db.QueryRow("SELECT COUNT(*) FROM broken_apps").Scan(&rows); err != nil || rows != 0 {
		t.Fatal(rows, err)
	}
}

func TestBrokenAppTimesStartAgain(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	r.sample(0, broken)
	// A request on the stack is open.
	r.held = true
	r.want(r.sample(10*minute, broken), "")
	r.held = false
	r.want(r.sample(minute, broken), "")
	// The target could not be read.
	r.s.ForgetApps(appTarget.ID)
	r.want(r.sample(10*minute, broken), "")
	// A restart of Brine: the first sight is not told, and what was told is
	// not told again.
	r.want(r.sample(2*minute, broken), "db and web crashed.")
	r.s.seen = nil
	r.want(r.sample(minute, broken), "")
	r.want(r.sample(10*minute, broken), "")
}

func TestBrokenAppAlertSaysWhatHappened(t *testing.T) {
	t.Parallel()
	for want, broken := range map[string]map[string]string{
		"notes killed":                         {"notes": "killed"},
		"db restarting, web unhealthy":         {"web": "unhealthy", "db": "restarting"},
		"db and web crashed":                   {"web": "crashed", "db": "crashed"},
		"cache, db and web no network":         {"web": "no network", "db": "no network", "cache": "no network"},
		"cache and web crashed, db restarting": {"web": "crashed", "db": "restarting", "cache": "crashed"},
	} {
		r := newAppRig(t)
		r.sample(0, AppSample{Broken: broken})
		got := r.sample(2*minute, AppSample{Broken: broken})
		if want = "media on Local: " + want + ". Open the stack."; got != want {
			t.Errorf("sent %q, want %q", got, want)
		}
	}
}

// The word is the one when the alert is made, and another one later is the same
// trouble.
func TestBrokenAppWithAnotherWordIsNotToldAgain(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	ctx := context.Background()
	endpoint, _, err := r.s.SaveEndpoint(ctx, Endpoint{Name: "apps", URL: "https://hooks.example.test/apps", Enabled: true, Events: []string{"stack.broken"}})
	testutil.OK(t, err)
	restarting := AppSample{Broken: map[string]string{"web": "restarting"}}
	crashed := AppSample{Broken: map[string]string{"web": "crashed"}}
	r.sample(0, crashed)
	r.want(r.sample(2*minute, restarting), "web restarting.")
	r.want(r.sample(minute, crashed), "")
	r.want(r.sample(10*minute, crashed), "")
	deliveries, err := r.s.Deliveries(ctx, endpoint.ID)
	testutil.OK(t, err)
	if len(deliveries) != 1 || !slices.Equal(deliveries[0].Event.Services, []string{"web"}) || !slices.Equal(deliveries[0].Event.ServiceWords, []string{"restarting"}) {
		t.Fatalf("%+v", deliveries)
	}
}

// An alert that was queued without the words says what it did then.
func TestBrokenAppAlertQueuedWithoutWords(t *testing.T) {
	t.Parallel()
	r := newAppRig(t)
	destinations, err := r.s.AlertDestinations(context.Background())
	testutil.OK(t, err)
	_, err = r.s.db.Exec("INSERT INTO alert_items(destination,subject,body,due) VALUES(?,?,?,?)", destinations[0].ID, appSubject(appStack.ID, appTarget.ID),
		[]byte(`{"kind":"app_broke","type":"stack.broken","state":"broken","stack":{"id":"st_media","name":"media","kind":"stack"},"target":{"id":"local","name":"Local","kind":"docker"},"services":["db","web"]}`), encodeTime(*r.now))
	testutil.OK(t, err)
	if got, want := r.sent(), "media on Local: broken: db, web. Open the stack."; got != want {
		t.Fatalf("sent %q, want %q", got, want)
	}
}
