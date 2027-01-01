package webhooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

type received struct {
	method, host, path string
	header             http.Header
	body               string
}

type fakeReceiver struct {
	got    []received
	status int
}

func (f *fakeReceiver) last(t *testing.T) received {
	t.Helper()
	if len(f.got) == 0 {
		t.Fatal("nothing was sent")
	}
	return f.got[len(f.got)-1]
}

// alertService sends everything to a local TLS server and keeps its own clock.
func alertService(t *testing.T) (*Service, *fakeReceiver, *time.Time) {
	t.Helper()
	s := testService(t, 10)
	now := clock(s, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
	return s, receive(t, s), now
}

// receive takes all that s sends, whatever the address.
func receive(t *testing.T, s *Service) *fakeReceiver {
	f := &fakeReceiver{status: 204}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		f.got = append(f.got, received{r.Method, r.Host, r.URL.Path, r.Header.Clone(), string(body)})
		w.WriteHeader(f.status)
	}))
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.InsecureSkipVerify = true // the fake server stands in for every host
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	s.client = &http.Client{Transport: transport}
	return f
}

func allKinds() (out []string) {
	for _, k := range AlertKinds() {
		out = append(out, k.ID)
	}
	return
}

func addDestination(t *testing.T, s *Service, in AlertInput) AlertDestination {
	t.Helper()
	if in.Kinds == nil {
		in.Kinds = allKinds()
	}
	if in.Origin == "" {
		in.Origin = "https://brine.example.com"
	}
	d, e := s.SaveAlertDestination(context.Background(), in)
	if e != nil {
		t.Fatal(e)
	}
	return d
}

// namedBlog names the stack and host of deployEvent, as the server does.
func namedBlog(context.Context, Resource, Resource) AlertName {
	return AlertName{Stack: "blog", Host: "nas", At: "local/blog"}
}

func deployEvent(id string, outcome Outcome, reason string) Event {
	e := testEvent(id)
	e.Stack = Resource{ID: "stack-1", Name: "blog", Kind: "stack"}
	e.Target = Resource{ID: "host_1", Name: "nas", Kind: "host"}
	e.Outcome, e.Reason = outcome, reason
	return e
}

func publish(t *testing.T, s *Service, e Event) {
	t.Helper()
	testutil.OK(t, s.Publish(context.Background(), e))
}

// sendDue is startAlert and then the wait for what it started.
func (s *Service) sendDue(ctx context.Context) (bool, error) {
	started := s.startAlert(ctx)
	s.sends.Wait()
	if encodeTime(s.now()) < s.pause.Load() {
		return started, errStorage
	}
	return started, nil
}

// drain lets the batch window pass and sends everything that is due.
func drain(t *testing.T, s *Service, now *time.Time) {
	t.Helper()
	*now = now.Add(alertWindow)
	for range 10 {
		sent, err := s.sendDue(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !sent {
			return
		}
	}
	t.Fatal("alerts never ran out")
}

func TestAlertRequestFormats(t *testing.T) {
	t.Parallel()
	const line = "blog on nas: deploy failed. Open the stack's History before retrying."
	const link = "https://brine.example.com/stacks/local/blog?tab=history"
	for name, tc := range map[string]struct {
		in    AlertInput
		check func(t *testing.T, r received)
	}{
		// https://docs.ntfy.sh/publish/
		"ntfy": {AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/alerts", Key: "tk_secret"}, func(t *testing.T, r received) {
			if r.host != "ntfy.example.com" || r.path != "/alerts" || r.body != line || r.header.Get("Title") != "Brine" || r.header.Get("Click") != link || r.header.Get("Authorization") != "Bearer tk_secret" {
				t.Fatalf("%+v", r)
			}
		}},
		// https://pushover.net/api
		"pushover": {AlertInput{Kind: AlertPushover, Address: "userkey", Key: "apptoken"}, func(t *testing.T, r received) {
			form, err := url.ParseQuery(r.body)
			if err != nil || r.host != "api.pushover.net" || r.path != "/1/messages.json" || r.header.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Fatalf("%+v", r)
			}
			if form.Get("token") != "apptoken" || form.Get("user") != "userkey" || form.Get("message") != line || form.Get("title") != "Brine" || form.Get("url") != link || form.Get("url_title") == "" {
				t.Fatalf("%v", form)
			}
		}},
		// https://docs.discord.com/developers/resources/webhook
		"discord": {AlertInput{Kind: AlertDiscord, Address: "https://discord.example.com/api/webhooks/1/tok"}, func(t *testing.T, r received) {
			var body struct {
				Content  string `json:"content"`
				Mentions struct {
					Parse []string `json:"parse"`
				} `json:"allowed_mentions"`
			}
			if json.Unmarshal([]byte(r.body), &body) != nil || body.Content != line+"\n"+link || body.Mentions.Parse == nil || len(body.Mentions.Parse) != 0 || r.path != "/api/webhooks/1/tok" || r.header.Get("Content-Type") != "application/json" || r.header.Get("Authorization") != "" {
				t.Fatalf("%+v", r)
			}
		}},
		// https://docs.slack.dev/messaging/sending-messages-using-incoming-webhooks
		"slack": {AlertInput{Kind: AlertSlack, Address: "https://slack.example.com/services/T/B/x"}, func(t *testing.T, r received) {
			var body map[string]string
			if json.Unmarshal([]byte(r.body), &body) != nil || len(body) != 1 || body["text"] != line+"\n"+link || r.path != "/services/T/B/x" || r.header.Get("Content-Type") != "application/json" {
				t.Fatalf("%+v", r)
			}
		}},
		"webhook": {AlertInput{Kind: AlertWebhook, Address: "https://in.example.com/brine", Key: "bearer"}, func(t *testing.T, r received) {
			var body alertMessage
			if json.Unmarshal([]byte(r.body), &body) != nil || body.Text != line || body.Link != link || len(body.Lines) != 1 || body.Lines[0].Kind != "deploy_failed" || body.Lines[0].Stack != "blog" || body.Lines[0].Host != "nas" || r.header.Get("Authorization") != "Bearer bearer" {
				t.Fatalf("%+v", r)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, now := alertService(t)
			addDestination(t, s, tc.in)
			s.cfg.NameAlert = namedBlog
			publish(t, s, deployEvent("evt_1", "failure", "execution_failed"))
			drain(t, s, now)
			if len(f.got) != 1 || f.got[0].method != http.MethodPost {
				t.Fatalf("%+v", f.got)
			}
			tc.check(t, f.got[0])
		})
	}
}

func TestAnotherVersionThatFailsIsToldToo(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"deploy_failed"}})
	for i, version := range []string{"a", "a", "b", "b", "a"} {
		e := deployEvent(fmt.Sprint("evt_", i), "failure", "execution_failed")
		e.Version = version
		publish(t, s, e)
		drain(t, s, now)
	}
	if len(f.got) != 3 {
		t.Fatalf("%d messages for the versions a, a, b, b, a", len(f.got))
	}
}

func TestAlertsSayOnceAndGatherBursts(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"deploy_failed", "rollback", "snapshot_failed"}})

	publish(t, s, deployEvent("evt_1", "failure", "execution_failed"))
	elsewhere := deployEvent("evt_ok_other", "success", "")
	elsewhere.Stack = Resource{ID: "stack-9", Name: "other", Kind: "stack"}
	publish(t, s, elsewhere)
	drain(t, s, now)
	publish(t, s, deployEvent("evt_2", "failure", "execution_failed"))
	drain(t, s, now)
	if len(f.got) != 1 {
		t.Fatalf("the same failure after a success of another stack: %+v", f.got)
	}
	// A success is not chosen here, but ends the state.
	publish(t, s, deployEvent("evt_3", "success", ""))
	publish(t, s, deployEvent("evt_4", "failure", "rolled_back"))
	other := deployEvent("evt_5", "failure", "execution_failed")
	other.Stack = Resource{ID: "stack-2", Name: "mail", Kind: "stack"}
	other.Snapshots = []EventSnapshot{{Service: "db", Operation: "save", State: "failed"}}
	publish(t, s, other)
	if sent, _ := s.sendDue(context.Background()); sent {
		t.Fatal("sent before the burst could gather")
	}
	drain(t, s, now)
	got := f.last(t).body
	if len(f.got) != 2 || got != "blog on nas: the update failed and was rolled back. Data was not restored; check the stack.\nmail on nas: a snapshot save failed (db). Open the stack's History." {
		t.Fatalf("burst: %q", got)
	}
	if f.last(t).header.Get("Click") != "https://brine.example.com/attention" {
		t.Fatal(f.last(t).header)
	}
}

func TestAlertsHostGoneAndBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a"})
	observe := func(availability Availability) {
		t.Helper()
		value := Observation{Availability: availability}
		if availability == "reported" {
			up := "available"
			value.Value = &up
		}
		base := Event{Type: "target.connectivity_changed", Target: Resource{ID: "host_1", Name: "nas", Kind: "host"}}
		testutil.OK(t, s.observeOne(ctx, "nas", base, value))
		testutil.OK(t, s.ReconcileMetadata(ctx))
		*now = now.Add(time.Second)
	}
	observe("reported")
	observe("unavailable")
	*now = now.Add(2 * time.Minute)
	drain(t, s, now)
	observe("reported")
	drain(t, s, now)
	if len(f.got) != 0 {
		t.Fatalf("a short absence was told: %+v", f.got)
	}
	observe("unavailable")
	*now = now.Add(hostGrace)
	drain(t, s, now)
	if f.last(t).body != "nas: cannot be reached for over 5 minutes. Check the host and its agent." {
		t.Fatal(f.last(t).body)
	}
	observe("reported")
	drain(t, s, now)
	if len(f.got) != 2 || f.last(t).body != "nas: connected again." {
		t.Fatalf("%+v", f.got)
	}
}

func TestAlertsRetryAreBoundedAndSurviveRestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, now := alertService(t)
	d := addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Key: "tk_secret"})
	f.status = 503
	publish(t, s, deployEvent("evt_1", "failure", ""))
	drain(t, s, now)
	list, err := s.AlertDestinations(ctx)
	if err != nil || list[0].Error != "The service answered HTTP 503." || list[0].Waiting != 1 {
		t.Fatalf("%+v %v", list, err)
	}

	// What waits and its attempts are stored.
	var attempts int
	if s.db.QueryRow("SELECT attempts FROM alert_destinations WHERE id=?", d.ID).Scan(&attempts) != nil || attempts != 1 {
		t.Fatal(attempts)
	}
	for range maxAttempts + 3 {
		*now = now.Add(2 * time.Hour)
		drain(t, s, now)
	}
	list, _ = s.AlertDestinations(ctx)
	if len(f.got) != maxAttempts || list[0].Waiting != 0 || list[0].Error == "" {
		t.Fatalf("%d sends, %+v", len(f.got), list)
	}

	f.status = 401
	refused := deployEvent("evt_2", "failure", "")
	refused.Stack = Resource{ID: "stack-2", Name: "mail", Kind: "stack"}
	publish(t, s, refused)
	drain(t, s, now)
	list, _ = s.AlertDestinations(ctx)
	if len(f.got) != maxAttempts+1 || list[0].Waiting != 0 || list[0].Error != "The service answered HTTP 401." {
		t.Fatalf("a refusal is not retried: %d %+v", len(f.got), list)
	}

	f.status = 200
	if failure, err := s.TestAlert(ctx, d.ID); err != nil || failure != "" {
		t.Fatal(failure, err)
	}
	list, _ = s.AlertDestinations(ctx)
	if list[0].Error != "" {
		t.Fatal("a delivered test clears the failure")
	}
}

func TestAlertKeysStayWriteOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, _ := alertService(t)
	d := addDestination(t, s, AlertInput{Kind: AlertDiscord, Address: "https://discord.example.com/api/webhooks/1/super-secret"})
	n := addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Key: "tk_super"})
	list, _ := s.AlertDestinations(ctx)
	shown, _ := json.Marshal(list)
	if strings.Contains(string(shown), "super") {
		t.Fatalf("%s", shown)
	}
	for _, column := range []string{"config", "secret"} {
		var count int
		if s.db.QueryRow("SELECT COUNT(*) FROM alert_destinations WHERE instr(CAST("+column+" AS TEXT),'super')>0").Scan(&count) != nil || count != 0 {
			t.Fatal("key stored in the clear in", column)
		}
	}
	// An edit that leaves them empty keeps them; a new address drops the key.
	addDestination(t, s, AlertInput{ID: d.ID, Kinds: []string{"host"}})
	addDestination(t, s, AlertInput{ID: n.ID, Address: "https://elsewhere.example.com/a"})
	for _, id := range []string{d.ID, n.ID} {
		if failure, err := s.TestAlert(ctx, id); err != nil || failure != "" {
			t.Fatal(failure, err)
		}
	}
	if f.got[0].path != "/api/webhooks/1/super-secret" || f.got[1].host != "elsewhere.example.com" || f.got[1].header.Get("Authorization") != "" {
		t.Fatalf("%+v", f.got)
	}
}

func TestAlertDestinationsAreChecked(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	ctx := context.Background()
	for name, in := range map[string]AlertInput{
		"plain http": {Kind: AlertNtfy, Address: "http://ntfy.example.com/a"},
		"loopback":   {Kind: AlertWebhook, Address: "https://127.0.0.1/a"},
		"metadata":   {Kind: AlertSlack, Address: "https://169.254.169.254/latest"},
		"user info":  {Kind: AlertDiscord, Address: "https://a:b@example.com/x"},
		"no kind":    {Address: "https://ntfy.example.com/a"},
		"no token":   {Kind: AlertPushover, Address: "user"},
		"header":     {Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Key: "a\r\nX: y"},
		"unknown":    {Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"nonsense.thing"}},
	} {
		if in.Kinds == nil {
			in.Kinds = []string{"host"}
		}
		if _, err := s.SaveAlertDestination(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The guard is the webhooks' own: a private address needs the operator's word.
func TestAlertsUseTheGuardedClient(t *testing.T) {
	t.Parallel()
	s := testService(t, 10)
	d := addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://192.168.1.10/a"})
	failure, err := s.TestAlert(context.Background(), d.ID)
	if err != nil || !strings.Contains(failure, "private network") || strings.Contains(failure, "192.168") {
		t.Fatal(failure, err)
	}
}

// A new event type is a kind a destination can choose, with no change here.
func TestAlertsOfferLaterEventTypes(t *testing.T) {
	saved := Catalog
	Catalog = append(Catalog[:len(Catalog):len(Catalog)], "stack.update_available")
	t.Cleanup(func() { Catalog = saved })
	var offered *AlertKind
	for _, k := range AlertKinds() {
		if k.ID == "stack.update_available" {
			offered = &k
		}
	}
	if offered == nil || offered.Default || offered.Label != "Update available" {
		t.Fatalf("%+v", offered)
	}
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{offered.ID}})
	e := deployEvent("evt_u", "", "")
	e.Type, e.Action = offered.ID, ""
	publish(t, s, e)
	drain(t, s, now)
	if f.last(t).body != "blog on nas: update available. Open the stack." {
		t.Fatal(f.last(t).body)
	}
}

func TestEveryEventTypeIsSaidInWords(t *testing.T) {
	labels := EventLabels()
	for _, typ := range Catalog {
		if eventWords[typ] == "" || labels[typ] == "" {
			t.Error("no words for", typ)
		}
	}
}

func TestAlertsSkippedSchedules(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"schedule_skipped"}})
	skip := func(id string) {
		t.Helper()
		if err := s.inTx(ctx, func(tx *sql.Tx) error {
			return s.publishSkipped(ctx, tx, IncomingRequest{ID: id, Reason: "schedule_missed", Binding: Trigger{StackID: "stack-1", TargetID: "host_1", Action: "deploy"}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	skip("req_1")
	skip("req_2")
	drain(t, s, now)
	if len(f.got) != 1 || f.last(t).body != "A stack: a scheduled deploy was skipped. Run it by hand if needed." {
		t.Fatalf("%+v", f.got)
	}
}

func TestAlertsTellOfAWaitingApprovalOnce(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{approvalWaiting, "auto_deploy_waiting"}})
	refused := deployEvent("evt_r", "", "waiting_for_approval")
	refused.Type, refused.Action = "operation.rejected", "deploy"
	publish(t, s, refused)
	waiting := deployEvent("evt_w", "", "")
	waiting.Type, waiting.Action = approvalWaiting, "deploy"
	publish(t, s, waiting)
	drain(t, s, now)
	if len(f.got) != 1 || f.last(t).body != "blog on nas: a deploy is waiting for approval. Open the stack." {
		t.Fatalf("%+v", f.got)
	}
}

func TestAlertsTellThatAMoveWaits(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"deploy_failed"}})
	waits := deployEvent("evt_m", "", "copy_differs")
	waits.Type, waits.Action = MoveWaiting, ""
	publish(t, s, waits)
	drain(t, s, now)
	if len(f.got) != 1 || f.last(t).body != "blog on nas: its move to another host stopped and needs you. Open the move." {
		t.Fatalf("%+v", f.got)
	}
}

func TestAlertsAutomaticApprovalInPlainWords(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"auto_deploy_waiting"}})
	refused := deployEvent("evt_r", "", "waiting_for_approval")
	refused.Type, refused.Action = "operation.rejected", "deploy"
	publish(t, s, refused)
	drain(t, s, now)
	if f.last(t).body != "blog on nas: an automatic deploy is waiting for approval. Open the stack." {
		t.Fatal(f.last(t).body)
	}
}

// A trigger that was refused while an agent's source is held is told for each
// action, and what a refused stop leaves is said.
func TestAlertsTellWhatAHeldStackDidNotDo(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{"auto_deploy_waiting"}})
	for i, step := range [][2]string{
		{"deploy", "blog on nas: an automatic deploy is waiting for you (agent_source_not_planned). Open the stack."},
		{"stop", "blog on nas: an automatic stop did not run, so the app keeps running (agent_source_not_planned). Open the stack."},
		{"plan", "blog on nas: an automatic plan did not run (agent_source_not_planned). Open the stack."},
	} {
		for again := range 2 {
			refused := deployEvent(fmt.Sprint("evt_", step[0], again), "", "agent_source_not_planned")
			refused.Type, refused.Action = "operation.rejected", step[0]
			publish(t, s, refused)
			drain(t, s, now)
		}
		if len(f.got) != i+1 || f.last(t).body != step[1] {
			t.Fatalf("%s: %d messages, the last %q", step[0], len(f.got), f.last(t).body)
		}
	}
}

func TestADestinationLimitedToStacksAndGroupsIsToldOfThoseOnly(t *testing.T) {
	t.Parallel()
	members := map[string][]string{"g1": {"stack-1"}}
	var unreadable error
	for name, c := range map[string]struct {
		stacks, groups []string
		broken         bool
		told           int
	}{
		"not limited":               {told: 1},
		"its stack":                 {stacks: []string{"stack-1"}, told: 1},
		"its group":                 {groups: []string{"g1"}, told: 1},
		"another stack":             {stacks: []string{"stack-2"}},
		"a group that is gone":      {groups: []string{"gone"}},
		"a group that is not known": {groups: []string{"gone"}, broken: true, told: 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, f, now := alertService(t)
			unreadable = nil
			if c.broken {
				unreadable = errors.New("unreadable")
			}
			s.cfg.GroupStacks = func(id string) ([]string, error) { return members[id], unreadable }
			addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/t", Stacks: c.stacks, Groups: c.groups})
			publish(t, s, deployEvent("e1", "failure", "execution_failed"))
			drain(t, s, now)
			if len(f.got) != c.told {
				t.Errorf("sent %d messages, want %d", len(f.got), c.told)
			}
		})
	}
}

func TestAlertsTellThatARoutineAsks(t *testing.T) {
	t.Parallel()
	s, f, now := alertService(t)
	addDestination(t, s, AlertInput{Kind: AlertNtfy, Address: "https://ntfy.example.com/a", Kinds: []string{RoutineAsking}})
	for i, id := range []string{"run_1:1:asking", "run_1:2:asking"} {
		e := deployEvent(id, "", "")
		e.Type, e.Source = RoutineAsking, Resource{ID: "rtn_1", Name: "nightly", Kind: "routine"}
		publish(t, s, e)
		drain(t, s, now)
		if len(f.got) != i+1 || !strings.Contains(f.last(t).body, "routine nightly waits for your answer. Open the routine.") ||
			f.last(t).header.Get("Click") != "https://brine.example.com/routines/rtn_1" {
			t.Fatalf("question %d: %+v", i+1, f.got)
		}
	}
}

// A destination that is added is told by default that a routine asks.
func TestARoutineThatAsksIsAmongTheDefaults(t *testing.T) {
	t.Parallel()
	var found []AlertKind
	for _, k := range AlertKinds() {
		if k.ID == RoutineAsking {
			found = append(found, k)
		}
	}
	if len(found) != 1 || !found[0].Default || found[0].Label != "A routine asks what to do" {
		t.Fatalf("%+v", found)
	}
}
