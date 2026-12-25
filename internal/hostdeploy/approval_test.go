package hostdeploy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// protect is a service whose stacks need a second person, and the setting it
// reads.
func protect(t *testing.T, f *fakeHost) (*Service, PlanInput, *store.Approval) {
	t.Helper()
	s, in := setup(t, f)
	set := &store.Approval{Required: true, By: "owner", At: time.Now().Add(-time.Hour).UTC()}
	s.Approval = func(string) (*store.Approval, error) { return set, nil }
	return s, in, set
}

func done() *applyStream {
	return &applyStream{msgs: []*agentapi.ApplyResponse{{Part: &agentapi.ApplyResponse_Result{Result: &agentapi.DeployResult{Outcome: string(OutcomeSucceeded)}}}}}
}

func planAs(t *testing.T, s *Service, ctx context.Context, in PlanInput) *Record {
	t.Helper()
	rec, err := s.Plan(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// plannedBy rewrites who a stored plan says made it.
func plannedBy(t *testing.T, s *Service, rec *Record, who string) {
	t.Helper()
	rec.PlannedBy = who
	if err := s.Store.Save(rec); err != nil {
		t.Fatal(err)
	}
}

func TestApplyAsksForASecondPerson(t *testing.T) {
	person := signedIn(t, auth.RoleOwner) // the local owner
	token := tokenContext(t)
	for name, c := range map[string]struct {
		planner string // "" keeps what Plan recorded
		approve context.Context
		age     time.Duration
		want    error
	}{
		"own plan, owners included": {"", person, 0, ErrOwnPlan},
		"another person's":          {"sso:bob", person, 0, nil},
		"an automatic deploy's":     {AutomaticPlanner, person, 0, nil},
		"a token":                   {"sso:bob", token, 0, ErrTokenCannot},
		"nobody":                    {"sso:bob", context.Background(), 0, ErrAutoCannot},
		"no planner recorded":       {"-", person, 0, ErrNoPlanner},
		"expired":                   {"sso:bob", person, ApprovalExpiry + time.Minute, ErrPlanExpired},
	} {
		f := newFake()
		f.apply = done()
		s, in, _ := protect(t, f)
		rec := planAs(t, s, person, in)
		if rec.PlannedBy != auth.LocalOwner {
			t.Fatalf("planned by %q", rec.PlannedBy)
		}
		rec.CreatedAt = rec.CreatedAt.Add(-c.age)
		switch c.planner {
		case "":
			plannedBy(t, s, rec, rec.PlannedBy)
		case "-":
			plannedBy(t, s, rec, "")
		default:
			plannedBy(t, s, rec, c.planner)
		}
		run, err := s.Apply(c.approve, applyIn(rec, in))
		if !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
			continue
		}
		if c.want != nil {
			cur, err := s.Store.Load(rec.Stack, rec.RequestID)
			if f.applies != 0 || err != nil || cur.State != StateReviewed || !errors.Is(c.want, ErrNeedsApproval) {
				t.Errorf("%s: sent %d times, record %v %v", name, f.applies, cur, err)
			}
			continue
		}
		wait(t, run)
		if cur, err := s.Store.Load(rec.Stack, rec.RequestID); err != nil || cur.ApprovedBy != auth.LocalOwner || f.applies != 1 {
			t.Errorf("%s: approved %v %v", name, cur, err)
		}
	}
}

func TestWhatNeedsASecondPerson(t *testing.T) {
	for _, action := range []Action{"", ActionUp, ActionUpdate, ActionDown, ActionTeardown, ActionRecover, ActionJob} {
		if !(&Record{Action: action}).NeedsSecondPerson() {
			t.Errorf("%q is free", action)
		}
	}
	for _, action := range []Action{ActionStart, ActionStop, ActionRestart} {
		if (&Record{Action: action}).NeedsSecondPerson() {
			t.Errorf("%q waits", action)
		}
	}
	if !(&Record{Action: ActionStart, GoBack: "x"}).NeedsSecondPerson() {
		t.Error("a start of earlier data is free")
	}
}

func TestSettingThatCannotBeReadRefuses(t *testing.T) {
	f := newFake()
	s, in := setup(t, f)
	person := signedIn(t, auth.RoleOwner)
	rec := planAs(t, s, person, in)
	s.Approval = func(string) (*store.Approval, error) { return nil, errors.New("disk") }
	if _, err := s.Apply(person, applyIn(rec, in)); err == nil || f.applies != 0 {
		t.Fatalf("sent: %v", err)
	}
}

func TestTurningItOffDoesNotSendWhatWaited(t *testing.T) {
	f := newFake()
	f.apply = done()
	s, in, set := protect(t, f)
	person := signedIn(t, auth.RoleOwner)
	rec := planAs(t, s, person, in)
	*set = store.Approval{Required: false, By: "owner", At: time.Now().UTC().Add(time.Millisecond)}
	if _, err := s.Apply(person, applyIn(rec, in)); !errors.Is(err, ErrApprovalOff) || f.applies != 0 {
		t.Fatalf("sent what waited: %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	again := planAs(t, s, person, in)
	run, err := s.Apply(person, applyIn(again, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
}

func TestAutomaticDeploysPlanAndWait(t *testing.T) {
	f := newFake()
	f.apply = done()
	s, in, _ := protect(t, f)
	var told []string
	s.OnWaiting = func(r *Record) { told = append(told, r.RequestID) }
	ran := false
	before := func() error { ran = true; return nil }
	ctx := context.Background()

	out, err := s.Automate(ctx, in, before)
	if !errors.Is(err, ErrNeedsApproval) || out.Sent || ran || f.applies != 0 {
		t.Fatalf("%+v %v", out, err)
	}
	first, err := s.Waiting(in.Stack)
	if err != nil || first == nil || first.PlannedBy != AutomaticPlanner {
		t.Fatalf("%+v %v", first, err)
	}
	// Asked again for the same thing, the same plan waits.
	if _, err := s.Automate(ctx, in, before); !errors.Is(err, ErrNeedsApproval) {
		t.Fatal(err)
	}
	if now, _ := s.Waiting(in.Stack); now.RequestID != first.RequestID || told[0] != told[len(told)-1] {
		t.Fatalf("replaced: %s by %s", first.RequestID, now.RequestID)
	}
	// Other variables are another plan.
	changed := in
	changed.Variables = map[string]string{"BRINE_VAR_A": "2"}
	_, _ = s.Automate(ctx, changed, before)
	if now, _ := s.Waiting(in.Stack); now.RequestID == first.RequestID {
		t.Fatal("not replaced")
	}
	// A person's waiting plan is never replaced, and a restart, which is free,
	// removes neither.
	person := signedIn(t, auth.RoleOwner)
	mine := planAs(t, s, person, in)
	// Nor does it hold an automatic one up.
	if _, err := s.Automate(ctx, in, before); !errors.Is(err, ErrNeedsApproval) {
		t.Fatalf("automatic beside a person's: %v", err)
	}
	if all, err := s.WaitingPlans(in.Stack); err != nil || len(all) != 2 || all[0].PlannedBy != AutomaticPlanner || all[1].RequestID != mine.RequestID {
		t.Fatalf("both should wait: %v %+v", err, all)
	}
	f.deploy.Actions = append(f.deploy.Actions, "restart")
	restart := in
	restart.Action = ActionRestart
	planAs(t, s, person, restart)
	if all, _ := s.WaitingPlans(in.Stack); len(all) != 2 {
		t.Fatal("a restart removed a waiting plan")
	}
}

func TestBackupRunsOnlyOnWhatWasApproved(t *testing.T) {
	f := newFake()
	f.apply = done()
	f.deploy.Actions = append(f.deploy.Actions, "job")
	s, in, set := protect(t, f)
	s.BackupJob = func(context.Context, string) (string, error) { return "backup", nil }
	ctx := context.Background()
	backup := in
	backup.Action, backup.Job, backup.PerRunVariable = ActionJob, "backup", "RUN"
	backup.Variables = map[string]string{"BRINE_VAR_A": "1", "RUN": "one"}

	// Never deployed: skipped, and nothing is left waiting.
	if _, err := s.Automate(ctx, backup, nil); !errors.Is(err, ErrBackupWaits) || f.applies != 0 {
		t.Fatal(err)
	}
	if w, _ := s.Waiting(in.Stack); w != nil {
		t.Fatalf("a backup waits: %+v", w)
	}

	person := signedIn(t, auth.RoleOwner)
	rec := planAs(t, s, ctx, in)
	// The person's waiting plan stays through a backup.
	_, _ = s.Automate(ctx, backup, nil)
	run, err := s.Apply(person, applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)

	f.apply = done()
	if out, err := s.Automate(ctx, backup, nil); err != nil || !out.Sent {
		t.Fatalf("after an approved deploy: %v", err)
	}
	other := backup
	other.Variables = map[string]string{"BRINE_VAR_A": "2", "RUN": "two"}
	if _, err := s.Automate(ctx, other, nil); !errors.Is(err, ErrBackupWaits) {
		t.Fatalf("other variables: %v", err)
	}
	// Protection turned on after an unapproved deploy lets that one be backed up.
	last, _ := s.Store.Load(in.Stack, rec.RequestID)
	last.ApprovedBy = ""
	if err := s.Store.Save(last); err != nil {
		t.Fatal(err)
	}
	f.apply = done()
	if _, err := s.Automate(ctx, backup, nil); !errors.Is(err, ErrBackupWaits) {
		t.Fatalf("unapproved since it was protected: %v", err)
	}
	set.At = time.Now().UTC()
	f.apply = done()
	if _, err := s.Automate(ctx, backup, nil); err != nil {
		t.Fatalf("deployed before it was protected: %v", err)
	}
}

// tokenContext is the context of a request sent with the owner's API token.
func tokenContext(t *testing.T) context.Context {
	t.Helper()
	const secret = "0123456789012345678901234567890123456789"
	a, err := auth.New(auth.Config{User: "owner", Password: "a password that is long enough", APIToken: secret})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+secret)
	var ctx context.Context
	a.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() })).ServeHTTP(httptest.NewRecorder(), r)
	if ctx == nil {
		t.Fatal("not admitted")
	}
	return context.WithoutCancel(ctx)
}

func TestChangedFilesRefuseAnApproval(t *testing.T) {
	f := newFake()
	f.apply = done()
	s, in, _ := protect(t, f)
	files := "tar bytes"
	sum := sha256.Sum256([]byte(files))
	f.uploaded = hex.EncodeToString(sum[:])
	current := func(context.Context, string) (Source, string, error) {
		return Source{Archive: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(files)), nil }}, in.Entrypoint, nil
	}
	s.Current = current
	person := signedIn(t, auth.RoleOwner)
	rec := planAs(t, s, context.Background(), in)
	files = "other bytes"
	if _, err := s.Apply(person, applyIn(rec, in)); !errors.Is(err, ErrFilesChanged) || f.applies != 0 {
		t.Fatalf("changed files: %v", err)
	}
	files = "tar bytes"
	s.Current = func(context.Context, string) (Source, string, error) { return Source{}, "", errors.New("gone") }
	if _, err := s.Apply(person, applyIn(rec, in)); err == nil || f.applies != 0 {
		t.Fatalf("unreadable files: %v", err)
	}
	s.Current = current
	run, err := s.Apply(person, applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
}

// An automatic plan counts as planned by everyone who changed what it reads
// since the last approved deploy: editing and then firing a trigger is not two
// people, whoever saved after.
func TestAutomaticPlanIsNotAChangersToApprove(t *testing.T) {
	person := signedIn(t, auth.RoleOwner) // the local owner
	for name, c := range map[string]struct {
		atPlan, since []string
		want          error
	}{
		"the approver changed it": {[]string{auth.LocalOwner}, nil, ErrOwnSource},
		"an earlier editor":       {[]string{auth.LocalOwner, "sso:bob"}, nil, ErrOwnSource},
		"changed after the plan":  {nil, []string{auth.LocalOwner}, ErrOwnSource},
		"cleared after the plan":  {[]string{auth.LocalOwner}, []string{}, ErrOwnSource},
		"somebody else did":       {[]string{"sso:bob"}, []string{"sso:bob"}, nil},
		"nobody is recorded":      {nil, nil, nil},
	} {
		f := newFake()
		f.apply = done()
		s, in, _ := protect(t, f)
		now := c.atPlan
		s.Changers = func(string) ([]string, error) { return now, nil }
		rec := planAs(t, s, context.Background(), in)
		if c.since != nil || c.atPlan == nil {
			now = c.since
		}
		run, err := s.Apply(person, applyIn(rec, in))
		if !errors.Is(err, c.want) || (c.want != nil && f.applies != 0) {
			t.Errorf("%s: %v, sent %d times", name, err, f.applies)
		}
		if err == nil {
			wait(t, run)
		}
	}
}

// Only an approved deploy that succeeded ends who changed the stack.
func TestAnApprovedDeployClearsTheChangers(t *testing.T) {
	person := signedIn(t, auth.RoleOwner)
	for name, c := range map[string]struct {
		approval bool
		outcome  string
		cleared  int
	}{
		"approved":     {true, string(OutcomeSucceeded), 1},
		"not approved": {false, string(OutcomeSucceeded), 0},
		"failed":       {true, "failed", 0},
	} {
		f := newFake()
		f.apply = done()
		f.apply.msgs[0].GetResult().Outcome = c.outcome
		s, in, set := protect(t, f)
		set.Required, set.At = c.approval, time.Now().Add(-time.Hour)
		cleared, before := 0, time.Now()
		s.ChangesDeployed = func(_ string, through time.Time) error {
			if through.Before(before) || through.After(time.Now()) {
				t.Errorf("%s: through %v", name, through)
			}
			cleared++
			return nil
		}
		rec := planAs(t, s, context.Background(), in)
		if !c.approval {
			rec = planAs(t, s, person, in)
		}
		run, err := s.Apply(person, applyIn(rec, in))
		if err != nil {
			t.Fatal(err)
		}
		wait(t, run)
		if min(cleared, 1) != c.cleared {
			t.Errorf("%s: cleared %d times", name, cleared)
		}
	}
}

func TestChangersThatCannotBeReadPlanNothing(t *testing.T) {
	f := newFake()
	s, in, _ := protect(t, f)
	s.Changers = func(string) ([]string, error) { return nil, errors.New("disk") }
	if _, err := s.Plan(context.Background(), in); err == nil {
		t.Fatal("planned")
	}
}

// Only the job that was the backup when the last approved deploy was sent runs
// with nobody asked.
func TestAnotherJobNamedAsTheBackupWaits(t *testing.T) {
	f := newFake()
	f.apply = done()
	f.deploy.Actions = append(f.deploy.Actions, "job")
	s, in, _ := protect(t, f)
	configured := "backup"
	s.BackupJob = func(context.Context, string) (string, error) { return configured, nil }
	person := signedIn(t, auth.RoleOwner)
	rec := planAs(t, s, context.Background(), in)
	run, err := s.Apply(person, applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)

	configured = "drop-database"
	job := in
	job.Action, job.Job, job.PerRunVariable = ActionJob, "drop-database", "RUN"
	job.Variables = map[string]string{"BRINE_VAR_A": "1", "RUN": "one"}
	f.apply = done()
	if out, err := s.Automate(context.Background(), job, nil); !errors.Is(err, ErrBackupWaits) || out.Sent {
		t.Fatalf("another job ran with no second person: %v", err)
	}
}

// A person's plan replaces their own waiting plan and leaves another's.
func TestAnothersWaitingPlanIsNotReplaced(t *testing.T) {
	f := newFake()
	f.apply = done()
	s, in, _ := protect(t, f)
	person := signedIn(t, auth.RoleOwner)
	theirs := planAs(t, s, person, in)
	plannedBy(t, s, theirs, "sso:bob")
	first := planAs(t, s, person, in)
	second := planAs(t, s, person, in)
	all, err := s.WaitingPlans(in.Stack)
	if err != nil || len(all) != 2 || all[0].RequestID != second.RequestID || all[1].RequestID != theirs.RequestID {
		t.Fatalf("waiting: %v %+v", err, all)
	}
	if _, err := s.Store.Load(in.Stack, first.RequestID); err == nil {
		t.Fatal("a person's own older plan stayed")
	}
	// After an approved deploy, an older plan is no longer waiting.
	plannedBy(t, s, second, "sso:carol")
	run, err := s.Apply(person, applyIn(second, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
	if all, err := s.WaitingPlans(in.Stack); err != nil || len(all) != 0 {
		t.Fatalf("still waiting: %v %+v", err, all)
	}
}

// The job recorded for the deploy is the one its plan was shown with.
func TestAnotherBackupJobNamedWhileThePlanWaitsIsNotApproved(t *testing.T) {
	f := newFake()
	f.apply = done()
	f.deploy.Actions = append(f.deploy.Actions, "job")
	s, in, _ := protect(t, f)
	configured := "backup"
	s.BackupJob = func(context.Context, string) (string, error) { return configured, nil }
	approver := signedIn(t, auth.RoleOwner)

	rec := planAs(t, s, context.Background(), in)
	plannedBy(t, s, rec, "sso:bob") // Bob planned; the review names the job "backup"
	configured = "drop-database"    // the schedule is changed while it waits
	_, err := s.Apply(approver, applyIn(rec, in))
	if !errors.Is(err, ErrBackupChanged) {
		t.Fatalf("approved with another job than was shown: %v", err)
	}
	// Planned again, the job shown is the new one.
	rec = planAs(t, s, context.Background(), in)
	plannedBy(t, s, rec, "sso:bob")
	if rec.BackupJob != "drop-database" {
		t.Fatalf("the plan names %q", rec.BackupJob)
	}
	configured = "backup"
	if _, err = s.MayApply(approver, rec); !errors.Is(err, ErrBackupChanged) {
		t.Fatalf("approved with another job than was shown: %v", err)
	}
	configured = "drop-database"
	run, err := s.Apply(approver, applyIn(rec, in))
	if err != nil {
		t.Fatal(err)
	}
	wait(t, run)
}

// A plan a token made was read by nobody, so whoever changed what it reads may
// not approve it, nor may the token's holder.
func TestAChangerCannotApproveAPlanATokenMade(t *testing.T) {
	f := newFake()
	f.apply = done()
	s, in, _ := protect(t, f)
	alice := signedIn(t, auth.RoleOwner) // the local owner
	s.Changers = func(string) ([]string, error) { return []string{auth.LocalOwner}, nil }

	rec := planAs(t, s, tokenContext(t), in)
	if !rec.ByToken {
		t.Fatal("the plan does not say a token made it")
	}
	if _, err := s.MayApply(alice, rec); err == nil {
		t.Error("the token's holder approves their token's plan")
	}
	plannedBy(t, s, rec, "sso:bob") // as a token of Bob's is recorded
	if _, err := s.Apply(alice, applyIn(rec, in)); !errors.Is(err, ErrOwnSource) {
		t.Fatalf("a changer approved what a token planned: %v", err)
	}
	// A person's plan is the way out.
	rec = planAs(t, s, alice, in)
	plannedBy(t, s, rec, "sso:bob")
	if rec.ByToken {
		t.Fatal("a person's plan is taken for a token's")
	}
	if _, err := s.MayApply(alice, rec); err != nil {
		t.Fatalf("a plan a person made: %v", err)
	}
}
