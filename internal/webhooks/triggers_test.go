package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

type testDispatcher struct {
	validate func(Trigger) error
	execute  func(Trigger, IncomingRequest) TriggerResult
	calls    int
}

func (d *testDispatcher) Validate(_ context.Context, t Trigger) error {
	if d.validate != nil {
		return d.validate(t)
	}
	return nil
}
func (d *testDispatcher) Execute(_ context.Context, t Trigger, r IncomingRequest) TriggerResult {
	d.calls++
	if d.execute != nil {
		return d.execute(t, r)
	}
	return TriggerResult{Status: "completed", OperationID: r.ID, Outcome: "success"}
}
func testTrigger(t *testing.T, s *Service) (Trigger, string) {
	t.Helper()
	tr, key, e := s.SaveTrigger(context.Background(), Trigger{Name: "Release", StackID: "example", TargetID: "local", Action: "plan", Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	return tr, key
}
func acceptRequest(s *Service, tr Trigger, key, body string, d TriggerDispatcher) (IncomingRequest, error) {
	ts := strconv.FormatInt(s.now().Unix(), 10)
	return s.Accept(context.Background(), tr.ID, ts, Sign([]byte(key), ts, []byte(body)), []byte(body), d)
}

func TestAuthenticatedIdempotentAcceptance(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	const body = `{"id":"release-1"}`
	r, e := acceptRequest(s, tr, key, body, d)
	if e != nil || r.Status != "accepted" || d.calls != 0 {
		t.Fatalf("accepted=%+v %v", r, e)
	}
	duplicate, e := acceptRequest(s, tr, key, body, nil)
	if e != nil || duplicate.ID != r.ID {
		t.Fatal("duplicate request not stable", e)
	}
	if _, e = acceptRequest(s, tr, key, `{ "id":"release-1"}`, d); !errors.Is(e, ErrConflict) {
		t.Fatal("payload collision accepted", e)
	}
	if _, e = acceptRequest(s, tr, key, `{"id":"release-2","action":"deploy"}`, d); !errors.Is(e, ErrInvalid) {
		t.Fatal("action override accepted", e)
	}
	if _, e = acceptRequest(s, tr, "wrong", body, d); !errors.Is(e, ErrUnauthorized) {
		t.Fatal("bad authentication accepted")
	}
	ts := strconv.FormatInt(s.now().Add(-time.Hour).Unix(), 10)
	if _, e = s.Accept(context.Background(), tr.ID, ts, Sign([]byte(key), ts, []byte(body)), []byte(body), d); !errors.Is(e, ErrUnauthorized) {
		t.Fatal("stale timestamp accepted")
	}
	if _, e = acceptRequest(s, tr, key, `{"id":"release-2"}`, d); !errors.Is(e, ErrBusy) {
		t.Fatal("overlapping request admitted")
	}
	if _, e = s.executeOne(context.Background(), d); e != nil {
		t.Fatal(e)
	}
	if d.calls != 1 {
		t.Fatal("execution not called once")
	}
	duplicate, e = acceptRequest(s, tr, key, body, d)
	if e != nil || duplicate.Status != "completed" {
		t.Fatal("outcome not retained", e)
	}
	s.executeOne(context.Background(), d)
	if d.calls != 1 {
		t.Fatal("duplicate execution")
	}
}
func TestRevocationAndRebinding(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"disable", "delete", "rotate", "rebind"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			s := testService(t, 10)
			tr, key := testTrigger(t, s)
			d := &testDispatcher{}
			acceptRequest(s, tr, key, `{"id":"release-1"}`, d)
			switch mode {
			case "disable":
				tr.Enabled = false
				s.SaveTrigger(ctx, tr)
			case "delete":
				s.DeleteTrigger(ctx, tr.ID, tr.Version)
			case "rotate":
				next, e := s.RotateTriggerSecret(ctx, tr.ID, tr.Version)
				if e != nil || next == key {
					t.Fatal("not rotated")
				}
			case "rebind":
				tr.Action = "restart"
				_, next, e := s.SaveTrigger(ctx, tr)
				if e != nil || next == "" || next == key {
					t.Fatal("rebind reused authority")
				}
			}
			s.executeOne(ctx, d)
			if d.calls != 0 {
				t.Fatal("revoked grant executed")
			}
			rows, _ := s.Requests(ctx, tr.ID)
			if rows[0].Status != "cancelled" {
				t.Fatal("queue not cancelled")
			}
			if _, e := acceptRequest(s, tr, key, `{"id":"another"}`, d); e == nil {
				t.Fatal("revoked key accepted")
			}
		})
	}
}
func TestExecutionRevalidationAndUnknownRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	acceptRequest(s, tr, key, `{"id":"restart-crash"}`, d)
	claimed, e := s.with(nil).claimIncoming(ctx)
	if e != nil || claimed.Status != "running" {
		t.Fatal("claim failed", e)
	}
	testutil.OK(t, s.recoverIncoming(ctx))
	rows, _ := s.Requests(ctx, tr.ID)
	if rows[0].Status != "unknown" || rows[0].Reason != "restart_requires_inspection" {
		t.Fatal("crash inferred a result")
	}
	s.executeOne(ctx, d)
	if d.calls != 0 {
		t.Fatal("uncertain action replayed")
	}
	if _, e := acceptRequest(s, tr, key, `{"id":"blocked-by-unknown"}`, d); !errors.Is(e, ErrBusy) {
		t.Fatal("unknown binding released", e)
	}
	testutil.OK(t, s.ResolveRequest(ctx, rows[0].ID, rows[0].UpdatedAt))
	acceptRequest(s, tr, key, `{"id":"revalidate"}`, d)
	d.validate = func(Trigger) error { return errors.New("unreadable protected state") }
	s.executeOne(ctx, d)
	if d.calls != 0 {
		t.Fatal("admission bypass")
	}
	rows, _ = s.Requests(ctx, tr.ID)
	found := false
	for _, r := range rows {
		if r.IdempotencyKey == "revalidate" {
			found = r.Status == "rejected"
		}
	}
	if !found {
		t.Fatal("denial not retained")
	}
}
func TestConcurrentDeliveryQueuesExactlyOnce(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	var wg sync.WaitGroup
	ids := make(chan string, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, e := acceptRequest(s, tr, key, `{"id":"shared-key"}`, d)
			if e != nil {
				t.Error(e)
				return
			}
			ids <- r.ID
		}()
	}
	wg.Wait()
	close(ids)
	first := ""
	for id := range ids {
		if first == "" {
			first = id
		}
		if id != first {
			t.Fatal("duplicate queue records")
		}
	}
	rows, e := s.Requests(context.Background(), tr.ID)
	if e != nil || len(rows) != 1 {
		t.Fatal("not exactly one acceptance", e)
	}
}
func TestRateExpiryAndUnsupported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	tr.RequestsPerMinute = 1
	tr.NoEndDate, tr.ExpiresAt = false, s.now().Add(30*24*time.Hour)
	tr, _, _ = s.SaveTrigger(ctx, tr)
	d := &testDispatcher{}
	if _, e := acceptRequest(s, tr, key, `{"id":"unsupported"}`, nil); !errors.Is(e, ErrUnsupported) {
		t.Fatal("missing dispatcher accepted")
	}
	acceptRequest(s, tr, key, `{"id":"first"}`, d)
	s.executeOne(ctx, d)
	if _, e := acceptRequest(s, tr, key, `{"id":"second"}`, d); !errors.Is(e, ErrRateLimited) {
		t.Fatal("rate limit ignored", e)
	}
	now := s.now()
	s.now = func() time.Time { return now.Add(31 * 24 * time.Hour) }
	if _, e := acceptRequest(s, tr, key, `{"id":"expired"}`, d); !errors.Is(e, ErrUnauthorized) {
		t.Fatal("expired grant accepted")
	}
}
func TestIngressIsNarrowAndHMACOnly(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	handler := s.Ingress(&testDispatcher{})
	body := `{"id":"http-one"}`
	ts := strconv.FormatInt(s.now().Unix(), 10)
	for _, tc := range []struct {
		method, path, signature string
		want                    int
	}{{"POST", "/hooks/" + tr.ID, "", 401}, {"GET", "/hooks/" + tr.ID, "", 404}, {"POST", "/hooks/" + tr.ID + "/extra", "", 404}, {"POST", "/hooks/" + tr.ID + "?action=deploy", "", 404}, {"POST", "/hooks/" + tr.ID, Sign([]byte(key), ts, []byte(body)), 202}} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Brine-Timestamp", ts)
		r.Header.Set("Brine-Signature", tc.signature)
		r.Header.Set("Authorization", "Bearer unrelated")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s %s got %d: %s", tc.method, tc.path, w.Code, w.Body.String())
		}
	}
}

func TestStacksOwnSchedulesAreNotLimitedTogether(t *testing.T) {
	t.Parallel()
	ctx, s := context.Background(), testService(t, 10)
	now := clock(s, time.Date(2030, 1, 1, 1, 0, 0, 0, time.UTC))
	const stacks = 60
	for i := range stacks {
		stack := fmt.Sprint("stack", i)
		saveRule(t, s, rule(stack))
		saveRule(t, s, backupSchedule(stack, "03:00"))
	}
	for i := range maxTriggers {
		if _, _, e := s.SaveTrigger(ctx, Trigger{Name: fmt.Sprint("hook", i), StackID: "example", TargetID: "local", Action: "plan", Enabled: true}); e != nil {
			t.Fatalf("trigger %d beside the stacks' own: %v", i, e)
		}
	}
	if _, _, e := s.SaveTrigger(ctx, Trigger{Name: "one more", StackID: "example", TargetID: "local", Action: "plan", Enabled: true}); !errors.Is(e, ErrCapacity) {
		t.Fatalf("past the limit: %v", e)
	}
	saveRule(t, s, rule("late"))
	if all, e := s.Triggers(ctx); e != nil || len(all) != 2*stacks+maxTriggers+1 {
		t.Fatalf("%d triggers listed, %v", len(all), e)
	}
	*now = now.Add(2 * time.Hour)
	queueDue(t, s)
	var backups int
	if e := s.db.QueryRow("SELECT COUNT(*) FROM incoming_requests WHERE status='accepted'").Scan(&backups); e != nil || backups != stacks {
		t.Fatalf("%d of %d backups queued, %v", backups, stacks, e)
	}
}

func TestRevocationDuringValidationPreventsDispatch(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"disable", "delete", "expiry"} {
		t.Run(mode, func(t *testing.T) {
			s := testService(t, 10)
			tr, key := testTrigger(t, s)
			tr.NoEndDate, tr.ExpiresAt = false, s.now().Add(30*24*time.Hour)
			tr, _, e := s.SaveTrigger(context.Background(), tr)
			if e != nil {
				t.Fatal(e)
			}
			d := &testDispatcher{}
			if _, e := acceptRequest(s, tr, key, `{"id":"revoke-during-validation"}`, d); e != nil {
				t.Fatal(e)
			}
			d.validate = func(Trigger) error {
				switch mode {
				case "disable":
					tr.Enabled = false
					_, _, e := s.SaveTrigger(context.Background(), tr)
					return e
				case "delete":
					return s.DeleteTrigger(context.Background(), tr.ID, tr.Version)
				case "expiry":
					now := s.now()
					s.now = func() time.Time { return now.Add(31 * 24 * time.Hour) }
				}
				return nil
			}
			if _, e := s.executeOne(context.Background(), d); e != nil {
				t.Fatal(e)
			}
			if d.calls != 0 {
				t.Fatal("revoked grant executed")
			}
			rows, _ := s.Requests(context.Background(), tr.ID)
			if rows[0].Status != "cancelled" {
				t.Fatal("revocation not retained")
			}
		})
	}
}
func TestRebindingCannotReadPriorReceipts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	d := &testDispatcher{}
	if _, e := acceptRequest(s, tr, key, `{"id":"release-shared"}`, d); e != nil {
		t.Fatal(e)
	}
	s.executeOne(ctx, d)
	tr.StackID = "different"
	tr, newKey, e := s.SaveTrigger(ctx, tr)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = acceptRequest(s, tr, newKey, `{"id":"release-shared"}`, d); !errors.Is(e, ErrConflict) {
		t.Fatal("new grant could read old receipt", e)
	}
}
func TestValidationWorkIsRateLimited(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, key := testTrigger(t, s)
	tr.RequestsPerMinute = 1
	tr, _, _ = s.SaveTrigger(context.Background(), tr)
	calls := 0
	d := &testDispatcher{validate: func(Trigger) error { calls++; return errors.New("sensitive admission failure") }}
	if _, e := acceptRequest(s, tr, key, `{"id":"first-denied"}`, d); !errors.Is(e, ErrUnsupported) {
		t.Fatal(e)
	}
	if _, e := acceptRequest(s, tr, key, `{"id":"second-denied"}`, d); !errors.Is(e, ErrRateLimited) {
		t.Fatal("validation work not bounded", e)
	}
	if calls != 1 {
		t.Fatal("over-limit validation executed")
	}
}

type anyPush struct{ testDispatcher }

func (*anyPush) Matches(context.Context, Trigger, Push) (bool, error) { return true, nil }

// Each kind of trigger, without an end date and with one.
func TestTriggerEndDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, kind := range []string{"signed", "push", "schedule"} {
		for _, ends := range []bool{false, true} {
			s := testService(t, 10)
			now := clock(s, time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC))
			tr := Trigger{Name: kind, StackID: "demo", TargetID: "local", Action: "deploy", Enabled: true}
			switch kind {
			case "push":
				tr.Action = ActionGitPush
			case "schedule":
				tr.Schedule = &DailySchedule{At: "10:05", Zone: "UTC"}
			}
			if ends {
				tr.ExpiresAt = now.Add(-time.Second)
				if _, _, e := s.SaveTrigger(ctx, tr); !errors.Is(e, ErrInvalid) {
					t.Fatal(kind, "saved with a past end date", e)
				}
				tr.ExpiresAt = now.Add(time.Hour)
			}
			tr, key, e := s.SaveTrigger(ctx, tr)
			if e != nil || tr.NoEndDate == ends || tr.ExpiresAt.IsZero() == ends {
				t.Fatal(kind, tr, e)
			}
			*now = time.Date(2090, 1, 1, 10, 5, 0, 0, time.UTC)
			d := &anyPush{}
			accepted := false
			switch kind {
			case "signed":
				_, e = acceptRequest(s, tr, key, `{"id":"later"}`, d)
				accepted = e == nil
				if ends && !errors.Is(e, ErrUnauthorized) {
					t.Fatal(kind, e)
				}
			case "push":
				const body = `{"ref":"refs/heads/main","repository":{}}`
				r := httptest.NewRequest(http.MethodPost, "/hooks/"+tr.ID, strings.NewReader(body))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("X-GitHub-Event", "push")
				r.Header.Set("X-GitHub-Delivery", "later")
				r.Header.Set("X-Hub-Signature-256", "sha256="+PushSignature([]byte(key), []byte(body)))
				w := httptest.NewRecorder()
				s.Ingress(d).ServeHTTP(w, r)
				accepted = w.Code == http.StatusAccepted
				if ends && w.Code != http.StatusUnauthorized {
					t.Fatal(kind, w.Code)
				}
			case "schedule":
				queueDue(t, s)
				rows, e := s.Requests(ctx, tr.ID)
				if e != nil {
					t.Fatal(e)
				}
				accepted = len(rows) == 1
			}
			if accepted == ends {
				t.Fatalf("%s with end date %v: accepted %v", kind, ends, accepted)
			}
		}
	}
}

// A missing date alone is not "no end date".
func TestMissingEndDateIsExpired(t *testing.T) {
	t.Parallel()
	if !(Trigger{}).Expired(time.Now()) {
		t.Fatal("a trigger with neither date nor NoEndDate runs")
	}
}

func TestUnresolvedPagesSurviveRetiredTriggerAndRecentTraffic(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	tr, _ := testTrigger(t, s)
	ctx := context.Background()
	old := s.now().Add(-48 * time.Hour)
	for i := 0; i < 455; i++ {
		status := RequestStatus("unknown")
		if i >= 205 {
			status = "completed"
		}
		if i == 204 {
			status = "running"
		}
		r := IncomingRequest{ID: fmt.Sprintf("req_%032d", i), TriggerID: tr.ID, IdempotencyKey: fmt.Sprint(i), Binding: tr, Status: status, CreatedAt: old, UpdatedAt: old}
		if i >= 205 {
			r.CreatedAt = s.now()
			r.UpdatedAt = s.now()
		}
		if _, e := s.db.Exec("INSERT INTO incoming_requests(id,trigger_id,idempotency_key,digest,binding,record,status,created,updated) VALUES(?,?,?,?,?,?,?,?,?)", r.ID, tr.ID, r.IdempotencyKey, "digest", marshal(tr), marshal(r), status, encodeTime(r.CreatedAt), encodeTime(r.UpdatedAt)); e != nil {
			t.Fatal(e)
		}
	}
	testutil.OK(t, s.DeleteTrigger(ctx, tr.ID, tr.Version))
	recent, e := s.Requests(ctx, "")
	if e != nil || len(recent) != 200 {
		t.Fatal("recent fixture", e, len(recent))
	}
	for _, r := range recent {
		if r.Status != "completed" {
			t.Fatal("fixture did not bury old unresolved")
		}
	}
	page, next, e := s.UnresolvedRequests(ctx, "")
	if e != nil || len(page) != 200 || next != page[199].ID {
		t.Fatal("first page", len(page), next, e)
	}
	// Removing a blocker on a prior page must not shift/skip the next page.
	if _, e = s.db.Exec("DELETE FROM incoming_requests WHERE id=?", page[0].ID); e != nil {
		t.Fatal(e)
	}
	last, end, e := s.UnresolvedRequests(ctx, next)
	if e != nil || len(last) != 5 || end != "" || last[4].Status != "running" {
		t.Fatal("last page", last, end, e)
	}
	for _, r := range last {
		if r.Binding.StackID != tr.StackID || r.Binding.TargetID != tr.TargetID {
			t.Fatal("binding lost")
		}
	}
	if _, _, e = s.UnresolvedRequests(ctx, "invalid cursor?"); e != ErrInvalid {
		t.Fatal("invalid cursor", e)
	}
	testutil.OK(t, s.Close())
	if _, _, e = s.UnresolvedRequests(ctx, ""); e != errStorage {
		t.Fatal("closed storage inferred empty")
	}
}

// A run's step is queued like a schedule's request: it needs no stored trigger,
// a backup step needs the schedule it names to stand, and an outcome nobody
// knows holds the stack.
func TestQueueStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := testService(t, 10)
	step := Trigger{ID: "run_1", Name: "nightly", StackID: "demo", TargetID: "local", Action: "restart", Enabled: true, NoEndDate: true}
	q, err := s.QueueStep(ctx, step)
	if err != nil || q.Reason != "run_step" || !q.Binding.Step {
		t.Fatalf("%+v %v", q, err)
	}
	d := &testDispatcher{execute: func(Trigger, IncomingRequest) TriggerResult { return TriggerResult{Status: "unknown"} }}
	if ran, err := s.executeOne(ctx, d); !ran || err != nil {
		t.Fatal(ran, err)
	}
	s.incoming.beside.Wait()
	if got, err := s.Request(ctx, q.ID); err != nil || got.Status != "unknown" {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := s.QueueStep(ctx, step); !errors.Is(err, ErrBusy) {
		t.Fatal("an unknown outcome did not hold the stack", err)
	}

	backup := saveBackup(t, s, backupSchedule("other", "10:00"))
	q, err = s.QueueStep(ctx, backup)
	if err != nil {
		t.Fatal(err)
	}
	testutil.OK(t, s.DeleteTrigger(ctx, backup.ID, backup.Version))
	d.calls = 0
	if _, err := s.executeOne(ctx, d); err != nil {
		t.Fatal(err)
	}
	s.incoming.beside.Wait()
	if got, err := s.Request(ctx, q.ID); err != nil || got.Status == "completed" || d.calls != 0 {
		t.Fatalf("ran a removed backup schedule: %+v %v", got, err)
	}
}
