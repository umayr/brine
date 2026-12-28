package updates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

type fake struct {
	stacks  []Stack
	deploys map[string]Deploy
	state   agentapi.UpdateState
	reason  agentapi.UpdateReason
	digest  string
	err     error
	unread  error // of the deploy record
	asked   []*agentapi.CheckImageUpdateRequest
	during  func()
	notSent string
	// What a listing answers, and how often one was asked for.
	versions    *agentapi.CheckImageVersionsResponse
	versionsErr error
	listed      int
}

func (f *fake) AskVersions(context.Context, string, *agentapi.CheckImageVersionsRequest) (*agentapi.CheckImageVersionsResponse, error) {
	f.listed++
	if f.versionsErr != nil {
		return nil, f.versionsErr
	}
	if f.versions == nil {
		return &agentapi.CheckImageVersionsResponse{State: current}, nil
	}
	return f.versions, nil
}

func (f *fake) Stacks() ([]Stack, error)       { return f.stacks, nil }
func (f *fake) Deploy(s Stack) (Deploy, error) { return f.deploys[s.Name], f.unread }
func (f *fake) Ask(_ context.Context, _ string, r *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	f.asked = append(f.asked, r)
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &agentapi.CheckImageUpdateResponse{State: f.state, Reason: f.reason, Digest: f.digest, ImageId: "sha256:run", NotSent: f.notSent}, nil
}

const (
	available = agentapi.UpdateState_UPDATE_STATE_AVAILABLE
	unchanged = agentapi.UpdateState_UPDATE_STATE_UNCHANGED
	current   = agentapi.UpdateState_UPDATE_STATE_CURRENT
	cannot    = agentapi.UpdateState_UPDATE_STATE_CANNOT_TELL
)

var born = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type fixture struct {
	*Checker
	fake  *fake
	clock time.Time
	path  string
}

func newFixture(t testing.TB, stacks int) *fixture {
	f := &fake{deploys: map[string]Deploy{}, state: current, digest: "sha256:one"}
	for i := range stacks {
		name := "s" + strconv.Itoa(i)
		f.stacks = append(f.stacks, Stack{ID: store.StackID(name), Name: name, Created: born})
		f.deploys[name] = Deploy{ID: "d1", Host: "local", Images: []Image{{Service: "web", Reference: "nginx:alpine"}}}
	}
	x := &fixture{fake: f, clock: born, path: filepath.Join(t.TempDir(), "checks.json")}
	x.open()
	return x
}

func (x *fixture) open() {
	x.Checker = Open(x.path, x.fake)
	x.now = func() time.Time { return x.clock }
	x.random = func(d time.Duration) time.Duration { return d / 2 }
}

func (x *fixture) after(d time.Duration) {
	x.clock = x.clock.Add(d)
	x.Pass(context.Background())
}

func (x *fixture) service(t *testing.T) Service {
	t.Helper()
	r, ok := x.Result(x.fake.stacks[0])
	if !ok || len(r.Services) != 1 {
		t.Fatal("no result", r, ok)
	}
	return r.Services[0]
}

func TestScheduleIsKeptAcrossRestarts(t *testing.T) {
	x := newFixture(t, 1)
	x.after(0)
	if len(x.fake.asked) != 0 {
		t.Fatal("a stack new to Brine waits its turn")
	}
	x.after(firstSpread)
	if len(x.fake.asked) != 1 || x.service(t).State != Current {
		t.Fatal(x.fake.asked)
	}
	x.open()
	x.after(Interval)
	if len(x.fake.asked) != 1 || x.service(t).State != Current {
		t.Fatal("checked again before its time, or forgot", len(x.fake.asked))
	}
	x.fake.state = unchanged
	x.after(Spread)
	if len(x.fake.asked) != 2 || x.fake.asked[1].GetKnownDigest() != "sha256:one" || x.fake.asked[1].GetKnownImageId() != "sha256:run" {
		t.Fatal(x.fake.asked)
	}
	if x.service(t).State != Current {
		t.Fatal(x.service(t))
	}
}

func TestADeployIsCheckedAtOnceAndOldResultsNotShown(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.state = available
	if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
		t.Fatal(err)
	}
	d := x.fake.deploys["s0"]
	d.ID = "d2"
	x.fake.deploys["s0"] = d
	if _, ok := x.Result(x.fake.stacks[0]); ok {
		t.Fatal("what was found before a deploy is not shown after it")
	}
	x.fake.state = current
	x.after(time.Minute)
	if x.service(t).State != Current {
		t.Fatal(x.service(t))
	}
	again := x.fake.stacks[0]
	again.Created = born.Add(time.Hour)
	if _, ok := x.Result(again); ok {
		t.Fatal("a stack made again has no result")
	}
}

func TestNeverDeployedIsNotAsked(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.deploys["s0"] = Deploy{Host: "local"}
	x.after(0)
	x.after(firstSpread)
	if len(x.fake.asked) != 0 {
		t.Fatal(x.fake.asked)
	}
	x.fake.stacks = nil
	x.after(time.Minute)
	if len(x.st.Stacks) != 0 {
		t.Fatal("a removed stack is forgotten")
	}
}

func TestAHostThatCannotCheckIsNotUpToDate(t *testing.T) {
	for _, err := range []error{ErrUnsupported, ErrHost} {
		x := newFixture(t, 1)
		x.fake.err = err
		if e := x.Check(context.Background(), x.fake.stacks[0]); e != nil {
			t.Fatal(e)
		}
		r, _ := x.Result(x.fake.stacks[0])
		if r.Note == "" || len(r.Services) != 0 {
			t.Fatal(r)
		}
	}
}

func TestAFailingRegistryBacksOff(t *testing.T) {
	x := newFixture(t, 3)
	x.fake.state, x.fake.reason = cannot, agentapi.UpdateReason_UPDATE_REASON_NO_ANSWER
	x.after(0)
	x.after(firstSpread)
	if len(x.fake.asked) != 1 {
		t.Fatal("the other stacks leave the registry alone", len(x.fake.asked))
	}
	x.after(backoff)
	x.after(backoff)
	if n := len(x.fake.asked); n != 2 {
		t.Fatal("one more try after the wait, then a longer one", n)
	}
	x.fake.state, x.fake.reason = current, 0
	if err := x.Check(context.Background(), x.fake.stacks[1]); err != nil || len(x.fake.asked) != 3 {
		t.Fatal("Check now asks anyway", err)
	}
}

// A login the registry refuses is tried once a check, not once a service, and
// then not in the background until a day has passed or the login changed.
func TestARefusedLoginIsNotTriedAgain(t *testing.T) {
	x := newFixture(t, 1)
	ref := "ghcr.io/acme/app:1"
	x.fake.deploys["s0"] = Deploy{ID: "d1", Host: "local", Images: []Image{{Service: "a", Reference: ref}, {Service: "b", Reference: ref}, {Service: "c", Reference: ref}}}
	x.fake.state, x.fake.reason = cannot, loginRefused
	asked := func(want int) {
		t.Helper()
		if len(x.fake.asked) != want {
			t.Fatalf("asked %d times, not %d", len(x.fake.asked), want)
		}
	}
	x.after(0)
	x.after(firstSpread)
	asked(1)
	r, _ := x.Result(x.fake.stacks[0])
	for _, s := range r.Services {
		if s.State != CannotTell || s.Reason != reasons[loginRefused] {
			t.Errorf("%+v", s)
		}
	}
	x.after(maxBackoff - time.Hour)
	asked(1)
	if err := x.Check(t.Context(), x.fake.stacks[0]); err != nil {
		t.Fatal(err)
	}
	asked(2)
	x.LoginChanged("ghcr.io")
	x.after(maxBackoff - time.Hour)
	asked(3)
}

// The old login's refusal can arrive after the new one was saved. It must not
// keep the new one from being tried.
func TestAnAnswerToTheOldLoginDoesNotHoldUpTheNew(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.deploys["s0"] = Deploy{ID: "d1", Host: "local", Images: []Image{{Service: "a", Reference: "ghcr.io/acme/app:1"}, {Service: "b", Reference: "ghcr.io/acme/app:1"}}}
	x.fake.state, x.fake.reason = cannot, loginRefused
	x.fake.during = func() {
		x.LoginChanged("ghcr.io")
		x.fake.during = nil
		x.fake.state, x.fake.reason = current, 0
	}
	first := *x.fake // the answer to the first question is still the refusal
	x.source = answers{x.fake, first}
	x.after(0)
	x.after(firstSpread)
	if len(x.fake.asked) != 2 {
		t.Fatalf("asked %d times: the second service was not tried with the new login", len(x.fake.asked))
	}
	if len(x.failed) != 0 {
		t.Error("the old refusal set the back-off")
	}
}

// answers gives the first question the answer from before what happened during it.
type answers struct {
	*fake
	first fake
}

func (a answers) Ask(ctx context.Context, host string, r *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	out, err := a.fake.Ask(ctx, host, r)
	if len(a.asked) == 1 {
		out = &agentapi.CheckImageUpdateResponse{State: a.first.state, Reason: a.first.reason}
	}
	return out, err
}

func TestWhyALoginWasNotSentIsSaid(t *testing.T) {
	for reason, want := range map[agentapi.UpdateReason]string{
		agentapi.UpdateReason_UPDATE_REASON_LOGIN_NOT_SENT: "the saved login was not sent: its token service uses http",
		agentapi.UpdateReason_UPDATE_REASON_PRIVATE_TOKENS: "the registry's token service is at a private address, which is not asked",
	} {
		x := newFixture(t, 1)
		x.fake.state, x.fake.reason, x.fake.notSent = cannot, reason, "its token service uses http"
		if reason != agentapi.UpdateReason_UPDATE_REASON_LOGIN_NOT_SENT {
			x.fake.notSent = "text of the host's own"
		}
		x.after(0)
		x.after(firstSpread)
		if s := x.service(t); s.State != CannotTell || s.Reason != want {
			t.Errorf("%+v", s)
		}
	}
}

func TestUnreadableLoginsAreSaid(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.err = ErrLogins
	x.after(0)
	x.after(firstSpread)
	if r, ok := x.Result(x.fake.stacks[0]); !ok || !strings.Contains(r.Note, "saved registry logins cannot be read") || len(r.Services) != 0 {
		t.Errorf("%+v", r)
	}
}

func TestEachNewDigestIsPublishedOnce(t *testing.T) {
	x := newFixture(t, 1)
	var published []string
	publish := func(_ context.Context, _ Stack, digest string, _ bool) error {
		published = append(published, digest)
		return nil
	}
	x.Publish, x.fake.state = publish, available
	check := func() {
		t.Helper()
		if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
			t.Fatal(err)
		}
	}
	check()
	first := x.service(t).Since
	x.clock = x.clock.Add(time.Hour)
	check()
	if !x.service(t).Since.Equal(*first) {
		t.Fatal("first seen moved")
	}
	x.open()
	x.Publish = publish
	check()
	x.fake.digest = "sha256:two"
	check()
	if len(published) != 2 {
		t.Fatal(published)
	}
}

// Neither a deploy record that could not be read once nor a host that was away
// makes what was found, and told, news again.
func TestAFailedCheckForgetsNothing(t *testing.T) {
	x := newFixture(t, 1)
	published := 0
	x.Publish = func(context.Context, Stack, string, bool) error { published++; return nil }
	x.fake.state = available
	check := func() {
		t.Helper()
		if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
			t.Fatal(err)
		}
	}
	check()
	found := x.service(t)
	x.fake.unread = errors.New("unreadable")
	check()
	x.fake.unread = nil
	if got := x.service(t); got.State != Available || !got.Checked.Equal(*found.Checked) {
		t.Fatalf("after an unreadable record: %+v", got)
	}
	x.clock = x.clock.Add(time.Hour)
	x.fake.err = ErrHost
	check()
	if r, _ := x.Result(x.fake.stacks[0]); r.Note == "" || x.service(t).State != Available || !x.service(t).Checked.Equal(*found.Checked) {
		t.Fatalf("with the host away: %+v", r)
	}
	x.fake.err = nil
	check()
	if published != 1 || !x.service(t).Since.Equal(*found.Since) {
		t.Fatalf("published %d times, %+v", published, x.service(t))
	}
}

func TestOffChecksNothingAndForgets(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.state = available
	_ = x.Check(context.Background(), x.fake.stacks[0])
	if err := x.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	x.open()
	if x.Enabled() {
		t.Fatal("off is remembered")
	}
	if _, ok := x.Result(x.fake.stacks[0]); ok {
		t.Fatal("kept a result that would go stale")
	}
	x.after(48 * time.Hour)
	x.after(48 * time.Hour)
	if len(x.fake.asked) != 1 {
		t.Fatal(x.fake.asked)
	}
}

func TestUnreadableStateIsNotWrittenOver(t *testing.T) {
	x := newFixture(t, 1)
	if err := os.WriteFile(x.path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	x.open()
	x.after(48 * time.Hour)
	if x.Err() == nil || x.Enabled() || x.SetEnabled(true) == nil || x.Check(context.Background(), x.fake.stacks[0]) == nil || len(x.fake.asked) != 0 {
		t.Fatal("unreadable state was used")
	}
	if data, _ := os.ReadFile(x.path); string(data) != "{" {
		t.Fatal(string(data))
	}
}

// The minutes between checks, which is nearly all of them.
func BenchmarkIdlePass50(b *testing.B) {
	x := newFixture(b, 50)
	x.after(0)
	x.after(firstSpread)
	for b.Loop() {
		x.Pass(context.Background())
	}
}

// All 50 due at once: the state is saved after each.
func BenchmarkCheckAll50(b *testing.B) {
	x := newFixture(b, 50)
	x.after(0)
	for b.Loop() {
		x.after(Interval + Spread)
	}
}

func TestABackedOffServiceKeepsWhenItWasAsked(t *testing.T) {
	x := newFixture(t, 2)
	x.Check(context.Background(), x.fake.stacks[0])
	asked := x.clock
	x.clock = x.clock.Add(Interval)
	x.fake.state, x.fake.reason = cannot, agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED
	x.Check(context.Background(), x.fake.stacks[1]) // the registry starts backing off
	x.fake.asked = nil
	x.clock = x.clock.Add(time.Minute)
	if err := x.check(context.Background(), x.fake.stacks[0], false); err != nil || len(x.fake.asked) != 0 {
		t.Fatal(err, x.fake.asked)
	}
	r, _ := x.Result(x.fake.stacks[0])
	if r.Asked() == nil || !r.Asked().Equal(asked) || r.Services[0].State != Current {
		t.Fatal(r.Asked(), asked, r.Services)
	}
	// After a deploy, what was found before it says nothing.
	d := x.fake.deploys["s0"]
	d.ID = "d2"
	x.fake.deploys["s0"] = d
	if err := x.check(context.Background(), x.fake.stacks[0], false); err != nil {
		t.Fatal(err)
	}
	if s := x.service(t); s.State != CannotTell || s.Checked != nil {
		t.Fatal(s)
	}
}

// The answer would be about the deploy before, and nothing would be known of the
// one that a person looks at.
func TestAskingWhileADeployEndsAnswersOfTheNewOne(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.state = available
	x.fake.during = func() {
		x.fake.during = nil
		x.fake.deploys["s0"] = Deploy{ID: "newer", Host: "local", Images: x.fake.deploys["s0"].Images}
	}
	if err := x.Check(t.Context(), x.fake.stacks[0]); err != nil {
		t.Fatal(err)
	}
	if _, ok := x.Result(x.fake.stacks[0]); !ok || len(x.fake.asked) != 2 {
		t.Fatal("known:", ok, "asked:", len(x.fake.asked))
	}
}

func TestTurningOffDropsACheckInFlight(t *testing.T) {
	for _, again := range []bool{false, true} {
		x := newFixture(t, 1)
		x.fake.state = available
		published := 0
		x.Publish = func(context.Context, Stack, string, bool) error { published++; return nil }
		x.fake.during = func() {
			if err := x.SetEnabled(false); err != nil {
				t.Fatal(err)
			}
			if again {
				_ = x.SetEnabled(true)
			}
		}
		if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
			t.Fatal(err)
		}
		x.open()
		if _, ok := x.Result(x.fake.stacks[0]); ok || published != 0 {
			t.Fatal("a forgotten result came back", published)
		}
	}
}

func TestAPinIsAskedByItsTag(t *testing.T) {
	x := newFixture(t, 1)
	pin := "nginx:alpine@sha256:" + strings.Repeat("a", 64)
	x.fake.deploys["s0"] = Deploy{ID: "d1", Images: []Image{{Service: "web", Reference: pin, Never: true}}}
	x.fake.state = agentapi.UpdateState_UPDATE_STATE_PIN_OUTDATED
	var pins []bool
	x.Publish = func(_ context.Context, _ Stack, _ string, pinned bool) error { pins = append(pins, pinned); return nil }
	for range 2 {
		if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := x.Result(x.fake.stacks[0])
	if r.Count(PinOutdated) != 1 || r.Count(Available) != 0 || len(pins) != 1 || !pins[0] {
		t.Fatal(r.Services, pins)
	}
	x.fake.deploys["s0"] = Deploy{ID: "d2", Images: []Image{{Service: "web", Reference: "nginx@sha256:" + strings.Repeat("a", 64)}}}
	x.fake.asked = nil
	_ = x.Check(context.Background(), x.fake.stacks[0])
	if s := x.service(t); s.State != CannotTell || len(x.fake.asked) != 0 {
		t.Fatal(s)
	}
}

// A result goes with the stack's ID, not with a stack named like it.
func TestResultsAreKeptByTheStacksID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-checks.json")
	c := Open(path, nil)
	c.st.Stacks["a"], c.st.Stacks["b"] = Result{Host: "of-b"}, Result{Host: "of-a"}
	c.prune([]Stack{{ID: "a", Name: "b"}})
	if got := Open(path, nil).st.Stacks; len(got) != 1 || got["a"].Host != "of-b" {
		t.Fatalf("%+v", got)
	}
}
