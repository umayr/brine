package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// movingHost is a synthetic host that keeps the contract of a move too.
type movingHost struct {
	*syntheticHost
	move  *hosttest.MoveHost
	calls agentapi.HostServiceClient
	// noFinish refuses the last step.
	noFinish bool
}

func newMovingHost(t *testing.T, host *syntheticHost) *movingHost {
	t.Helper()
	m := &movingHost{syntheticHost: host, move: &hosttest.MoveHost{Data: map[string][]byte{}}}
	calls, stop, err := m.move.Dial()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	m.calls = calls
	return m
}

func (m *movingHost) SurveyMove(ctx context.Context, in *agentapi.SurveyMoveRequest, o ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.SurveyMoveResponse], error) {
	return m.calls.SurveyMove(ctx, in, o...)
}
func (m *movingHost) CheckMoveTarget(ctx context.Context, in *agentapi.CheckMoveTargetRequest, o ...grpc.CallOption) (*agentapi.CheckMoveTargetResponse, error) {
	return m.calls.CheckMoveTarget(ctx, in, o...)
}
func (m *movingHost) MarkMove(ctx context.Context, in *agentapi.MarkMoveRequest, o ...grpc.CallOption) (*agentapi.MarkMoveResponse, error) {
	return m.calls.MarkMove(ctx, in, o...)
}
func (m *movingHost) MoveStatus(ctx context.Context, in *agentapi.MoveStatusRequest, o ...grpc.CallOption) (*agentapi.MoveStatusResponse, error) {
	return m.calls.MoveStatus(ctx, in, o...)
}
func (m *movingHost) ReadMoveData(ctx context.Context, in *agentapi.ReadMoveDataRequest, o ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ReadMoveDataResponse], error) {
	return m.calls.ReadMoveData(ctx, in, o...)
}
func (m *movingHost) WriteMoveData(ctx context.Context, o ...grpc.CallOption) (grpc.ClientStreamingClient[agentapi.WriteMoveDataRequest, agentapi.WriteMoveDataResponse], error) {
	return m.calls.WriteMoveData(ctx, o...)
}
func (m *movingHost) VerifyMoveData(ctx context.Context, in *agentapi.VerifyMoveDataRequest, o ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.VerifyMoveDataResponse], error) {
	return m.calls.VerifyMoveData(ctx, in, o...)
}
func (m *movingHost) FinishMove(ctx context.Context, in *agentapi.FinishMoveRequest, o ...grpc.CallOption) (*agentapi.FinishMoveResponse, error) {
	if m.noFinish {
		return &agentapi.FinishMoveResponse{Answer: &agentapi.MoveAnswer{Answer: &agentapi.MoveAnswer_Refusal{Refusal: &agentapi.Refusal{Reason: "move_state", Detail: "the record is damaged"}}}}, nil
	}
	return m.calls.FinishMove(ctx, in, o...)
}
func (m *movingHost) CancelMove(ctx context.Context, in *agentapi.CancelMoveRequest, o ...grpc.CallOption) (*agentapi.CancelMoveResponse, error) {
	return m.calls.CancelMove(ctx, in, o...)
}

// movingDir is syntheticDir with a host that moves stacks.
type movingDir struct {
	syntheticDir
	host *movingHost
}

func (d movingDir) Client(id string) (agentapi.HostServiceClient, error) {
	if id != "h1" {
		return nil, hosts.ErrNotFound
	}
	return d.host, nil
}

type moveRig struct {
	*classFixture
	t        *testing.T
	old, new *movingHost
}

// newMoveRig is a Brine whose stack "example" runs on this machine and can move
// to the paired host "edge".
func newMoveRig(t *testing.T) *moveRig {
	t.Helper()
	s, _, _, local := dispatcherServer(t)
	lab, err := hosttest.NewLab(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lab.Close)
	r := &moveRig{t: t, old: newMovingHost(t, local), new: newMovingHost(t, &syntheticHost{outcome: "succeeded"})}
	size, files := uint64(4096), uint64(2)
	r.old.move.Data["example_db"] = []byte(strings.Repeat("row ", 1024))
	r.old.move.Survey = &agentapi.MoveSurvey{Items: []*agentapi.MoveItem{{Kind: "volume", Name: "example_db", SizeBytes: &size, FileCount: &files}},
		Reasons: []*agentapi.MoveReason{{Code: "snapshots_stay", Warning: true, Detail: "saved snapshots stay here"}}}
	s = remake(t, s, func(d *Deps) {
		d.Hosts.Local, d.Hosts.Paired, d.Pairing = r.old, movingDir{syntheticDir{r.new.syntheticHost}, r.new}, lab.Manager()
	})
	r.classFixture = &classFixture{s: s, authn: s.Auth}
	r.owner = r.signIn(t, "admin", "fixture-only-password")
	t.Cleanup(s.moves.Stop)
	return r
}

func (r *moveRig) serve(req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r.s.router.ServeHTTP(w, req)
	return w
}

func (r *moveRig) form(p principal, path string, form url.Values) *httptest.ResponseRecorder {
	req := fixtureRequest(http.MethodPost, path, form.Encode())
	req.AddCookie(p.cookie)
	req.Header.Set("X-CSRF-Token", p.csrf)
	return r.serve(req)
}

// at is the address of the stack's page, on the host it is on now.
func (r *moveRig) at() string {
	st, err := r.s.Stacks.Get("example")
	testutil.OK(r.t, err)
	return "/stacks/" + cmp.Or(st.Host, "local") + "/example"
}

// The move page reads itself again while the move changes the address it was
// read from.
func TestTheMovePageFollowsItsStack(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	r.start()
	r.until("done", func() bool { return r.last().State == moves.Done })
	panel := r.serve(r.as(r.owner, false, http.MethodGet, "/web/stacks/local/example/move"))
	if to := panel.Header().Get("HX-Redirect"); panel.Code != http.StatusOK || to != "/stacks/edge/example/move" {
		t.Errorf("the panel: %d %q", panel.Code, to)
	}
	page := r.serve(r.as(r.owner, false, http.MethodGet, "/stacks/local/example/move"))
	if to := page.Header().Get("Location"); page.Code != http.StatusSeeOther || to != "/stacks/edge/example/move" {
		t.Errorf("the page: %d %q", page.Code, to)
	}
	api := r.serve(r.as(r.owner, false, http.MethodGet, "/api/stacks/local/example/move"))
	if api.Code != http.StatusOK || !strings.Contains(api.Body.String(), `"state":"done"`) {
		t.Errorf("the API: %d %s", api.Code, api.Body)
	}
	// The host said by its ID is the same host.
	if w := r.serve(r.as(r.owner, false, http.MethodGet, "/api/stacks/h1/example/move")); w.Code != http.StatusOK {
		t.Errorf("by ID: %d %s", w.Code, w.Body)
	}
	// Another host and another name lead nowhere.
	for _, at := range []string{"/stacks/other/example/move", "/stacks/local/absent/move"} {
		if w := r.serve(r.as(r.owner, false, http.MethodGet, at)); w.Code != http.StatusNotFound {
			t.Errorf("%s: %d", at, w.Code)
		}
	}
}

// A return takes the stack off the host it went to, so that address follows too.
func TestTheMovePageFollowsAReturn(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	r.start()
	r.until("done", func() bool { return r.last().State == moves.Done })
	if w := r.form(r.owner, "/web"+r.at()+"/move/return", url.Values{"move": {r.last().ID}, "confirm": {"example"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("return: %d %s", w.Code, w.Body)
	}
	r.until("returned", func() bool { return r.last().State == moves.Returned })
	if w := r.serve(r.as(r.owner, false, http.MethodGet, "/api/stacks/h1/example/move")); w.Code != http.StatusOK {
		t.Errorf("the API, by the ID of the host it left: %d %s", w.Code, w.Body)
	}
	panel := r.serve(r.as(r.owner, false, http.MethodGet, "/web/stacks/edge/example/move"))
	if to := panel.Header().Get("HX-Redirect"); to != "/stacks/local/example/move" {
		t.Errorf("the panel: %d %q", panel.Code, to)
	}
}

// A request that falls together with the change of host finds the stack before
// it or after it.
func TestAMoveIsFoundWhileItChangesTheHost(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	r.start()
	r.until("done", func() bool { return r.last().State == moves.Done })
	stop, stopped := make(chan struct{}), make(chan error)
	go func() {
		for {
			for _, host := range []string{"", "h1"} {
				if err := r.s.Stacks.SetHost("example", host); err != nil {
					stopped <- err
					return
				}
			}
			select {
			case <-stop:
				stopped <- nil
				return
			default:
			}
		}
	}()
	for _, at := range []string{"/api/stacks/local/example/move", "/stacks/local/example/move", "/web/stacks/local/example/move"} {
		missed := 0
		for range 100 {
			if w := r.serve(r.as(r.owner, false, http.MethodGet, at)); w.Code != http.StatusOK && w.Code != http.StatusSeeOther {
				missed++
			}
		}
		if missed > 0 {
			t.Errorf("%s: %d of 100 requests did not find the stack", at, missed)
		}
	}
	close(stop)
	testutil.OK(t, <-stopped)
}

func (r *moveRig) page(path string) string {
	w := r.serve(r.as(r.owner, false, http.MethodGet, path))
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "template error") {
		r.t.Errorf("%s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

func (r *moveRig) last() moves.View {
	r.t.Helper()
	st, err := r.s.Stacks.Get("example")
	if err != nil {
		r.t.Fatal(err)
	}
	v, err := r.s.moves.Get("example", webhookStackID(st))
	if err != nil && !errors.Is(err, moves.ErrNotFound) {
		r.t.Fatal(err)
	}
	return v
}

func (r *moveRig) until(what string, ok func() bool) {
	r.t.Helper()
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if ok() {
			return
		}
	}
	r.t.Fatalf("not %s: %+v", what, r.last())
}

const moveAt = "/web/stacks/local/example/move"

// review reviews the move to the paired host and returns its ID.
func (r *moveRig) review() string {
	r.t.Helper()
	if w := r.form(r.owner, moveAt+"/review", url.Values{"host": {"h1"}}); w.Code != http.StatusSeeOther {
		r.t.Fatalf("review: %d %s", w.Code, w.Body)
	}
	st, _ := r.s.Stacks.Get("example")
	var review moves.Review
	r.until("reviewed", func() bool {
		review, _ = r.s.moves.ReviewOf("example", webhookStackID(st))
		return review.Ready()
	})
	return review.ID
}

func (r *moveRig) start() {
	r.t.Helper()
	if w := r.form(r.owner, moveAt+"/start", url.Values{"review": {r.review()}, "confirm": {"example"}}); w.Code != http.StatusSeeOther {
		r.t.Fatalf("start: %d %s", w.Code, w.Body)
	}
}

// While the move waits, everything else that would act on the stack is refused,
// and its pages say so. Then it goes on, and back.
func TestMoveOfAStackThroughItsPages(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	st, _ := r.s.Stacks.Get("example")
	d := r.s.webhookDispatcher.(*webhookDispatcher)
	trigger, _, err := r.s.webhooks.SaveTrigger(t.Context(), webhooks.Trigger{Name: "nightly", StackID: webhookStackID(st), TargetID: d.localTargetID(), Action: "deploy", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	endpoint, _, err := r.s.webhooks.SaveEndpoint(t.Context(), webhooks.Endpoint{Name: "moves", URL: "https://hooks.example.test/moves", Enabled: true, Events: []string{webhooks.MoveWaiting}})
	if err != nil {
		t.Fatal(err)
	}
	contains(t, r.page("/stacks/local/example"), `href="/stacks/local/example/move"`)
	r.new.move.Spoil = 1
	r.review()
	contains(t, r.page("/stacks/local/example/move"), "example_db", "saved snapshots stay here", "The trigger nightly", "Move")
	r.start()
	r.until("waiting", func() bool { return r.last().Waits() })
	if v := r.last(); v.Step != moves.Copy || v.Why.Code != "copy_differs" || r.old.appliesNow() != 1 {
		t.Fatalf("%+v", v)
	}

	if got := run(d, trigger, "held"); got.Status != "rejected" || got.Reason != "stack_moving" {
		t.Errorf("a trigger was not held: %+v", got)
	}
	if w := r.form(r.owner, "/web/stacks/local/example/host/plan", url.Values{"action": {"up"}}); !strings.Contains(w.Body.String(), "being moved") {
		t.Errorf("plan: %s", w.Body)
	}
	if w := r.form(r.owner, "/web/stacks/local/example/host", url.Values{"host": {"h1"}}); !strings.Contains(w.Body.String(), "being moved") {
		t.Errorf("set target: %s", w.Body)
	}
	for _, body := range []string{`{}`, `{"remove_containers":true,"confirm":"example"}`} {
		req := fixtureRequest(http.MethodDelete, "/api/stacks/local/example", body)
		req.AddCookie(r.owner.cookie)
		req.Header.Set("X-CSRF-Token", r.owner.csrf)
		req.Header.Set("Content-Type", "application/json")
		if w := r.serve(req); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "being moved") {
			t.Errorf("delete %s: %d %s", body, w.Code, w.Body)
		}
	}
	if err := r.s.deploys.Requests.NotMoving(t.Context(), "example"); !errors.Is(err, hostdeploy.ErrStackMoving) {
		t.Errorf("the hold: %v", err)
	}
	// The record on disk holds it too.
	if err := moves.Open(r.s.Config.DataDir+"/moves", nil).Held("example"); !errors.Is(err, hostdeploy.ErrStackMoving) {
		t.Errorf("the hold after a restart: %v", err)
	}
	if w := r.form(r.owner, moveAt+"/review", url.Values{"host": {"h1"}}); w.Code != http.StatusConflict {
		t.Errorf("a second move was reviewed: %d", w.Code)
	}
	if r.old.appliesNow() != 1 || r.new.appliesNow() != 0 {
		t.Error("something was sent")
	}
	contains(t, r.page("/stacks/local/example/move"), "Waits for you", "neither host starts it", `id="move-continue"`, `id="move-cancel"`)
	contains(t, r.page("/stacks/local/example"), "waits for you", "Open move")
	contains(t, r.page("/web/stacks"), "move waits for you", `href="/stacks/local/example"`)
	contains(t, r.page("/attention"), "Move waits for you", `href="/stacks/local/example/move"`)

	id := r.last().ID
	if w := r.form(r.owner, "/web"+r.at()+"/move/continue", url.Values{"move": {id}}); w.Code != http.StatusSeeOther {
		t.Fatalf("continue: %d %s", w.Code, w.Body)
	}
	r.until("done", func() bool { return r.last().State == moves.Done })
	if st, _ = r.s.Stacks.Get("example"); st.Host != "h1" || r.new.appliesNow() != 0 {
		t.Fatalf("target %q, %d applied on the new host", st.Host, r.new.appliesNow())
	}
	contains(t, r.page(r.at()+"/move"), "The trigger nightly", "is still for", "docker volume rm example_db", "Move back", "is lost to it")
	if got := run(d, trigger, "tied"); got.Status != "rejected" {
		t.Errorf("a trigger of the old host ran: %+v", got)
	}

	var api struct{ ID, State string }
	w := r.serve(r.as(r.owner, false, http.MethodGet, "/api"+r.at()+"/move"))
	if json.Unmarshal(w.Body.Bytes(), &api) != nil || api.ID != id || api.State != "done" || strings.Contains(w.Body.String(), "survey") {
		t.Errorf("the API says %s", w.Body)
	}

	if w := r.form(r.owner, "/web"+r.at()+"/move/return", url.Values{"move": {id}, "confirm": {"exampl"}}); w.Code != http.StatusBadRequest {
		t.Errorf("returned without the name: %d", w.Code)
	}
	if w := r.form(r.owner, "/web"+r.at()+"/move/return", url.Values{"move": {id}, "confirm": {"example"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("return: %d %s", w.Code, w.Body)
	}
	r.until("returned", func() bool { return r.last().State == moves.Returned })
	if st, _ = r.s.Stacks.Get("example"); st.Host != "" {
		t.Errorf("target %q", st.Host)
	}

	r.s.audit.Flush()
	log := r.page("/settings/audit")
	contains(t, log, "stack.move.start", "stack.move.survey", "stack.move.down", "stack.move.copy", "stack.move.finish", "stack.move.continue", "stack.move.return")
	deliveries, err := r.s.webhooks.Deliveries(t.Context(), endpoint.ID)
	if err != nil {
		t.Fatal(err)
	}
	told := 0
	for _, d := range deliveries {
		if d.Event.Type == webhooks.MoveWaiting && d.Event.Reason == "copy_differs" {
			told++
		}
	}
	if told != 1 {
		t.Errorf("told %d times that the move waits", told)
	}
}

// A move that the new host does not finish still holds the stack, and can be
// returned from.
func TestReturnFromAMoveThatWaitsAtItsEnd(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	r.new.noFinish = true
	r.start()
	r.until("waiting", func() bool { return r.last().Waits() })
	v := r.last()
	if st, _ := r.s.Stacks.Get("example"); v.Step != moves.Finish || st.Host != "h1" {
		t.Fatalf("on %q: %+v", st.Host, v)
	}
	contains(t, r.page(r.at()+"/move"), "Move back")
	if w := r.form(r.owner, "/web"+r.at()+"/move/return", url.Values{"move": {v.ID}, "confirm": {"example"}}); w.Code != http.StatusSeeOther {
		t.Fatalf("return: %d %s", w.Code, w.Body)
	}
	r.until("returned", func() bool { return r.last().State == moves.Returned })
	if st, _ := r.s.Stacks.Get("example"); st.Host != "" || len(r.new.move.Data) != 0 {
		t.Errorf("target %q, %d copies left on the new host", st.Host, len(r.new.move.Data))
	}
}

func TestMoveRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		set  func(*moveRig)
		want string
	}{
		"second person": {func(r *moveRig) { _ = r.s.Stacks.SetApproval("example", true, "ada") }, "second person"},
		"no access":     {func(r *moveRig) { r.new.readOnly = true }, "no deploy access"},
		"brine itself": {func(r *moveRig) {
			r.old.existing = []*agentapi.Container{{Name: "brine", Stack: "example", Self: true}}
		}, "runs Brine"},
		"the new host": {func(r *moveRig) {
			r.new.move.Stops = []*agentapi.MoveReason{{Code: "engine_kind", Detail: "the engines differ"}}
		}, "the engines differ"},
		"a mark left there": {func(r *moveRig) {
			r.new.move.Stops = []*agentapi.MoveReason{{Code: "stack_moving", Detail: "marked"}}
		}, "End the unfinished move on edge"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newMoveRig(t)
			tc.set(r)
			id := r.review()
			page := r.page(r.at() + "/move")
			contains(t, page, "cannot be moved yet", tc.want)
			if strings.Contains(page, `id="move-start"`) {
				t.Error("the page offers to start")
			}
			if w := r.form(r.owner, moveAt+"/start", url.Values{"review": {id}, "confirm": {"example"}}); w.Code != http.StatusConflict || r.old.appliesNow() != 0 {
				t.Errorf("started: %d, %d sent", w.Code, r.old.appliesNow())
			}
		})
	}
}

// Nobody but an owner with a browser session and its CSRF token changes a move,
// and only an account sees one.
func TestMoveRoutesDeny(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	review := r.review()
	viewer, deployer := r.session(t, "vera", auth.RoleViewer), r.session(t, "dan", auth.RoleDeployer)
	forms := map[string]url.Values{
		"review": {"host": {"h1"}}, "start": {"review": {review}, "confirm": {"example"}}, "cancel": {"move": {"x"}}, "continue": {"move": {"x"}},
		"return": {"move": {"x"}, "confirm": {"example"}}, "unmark": {"host": {"h1"}, "confirm": {"example"}},
	}
	for name, form := range forms {
		at := moveAt + "/" + name
		if w := r.serve(fixtureRequest(http.MethodPost, at, form.Encode())); w.Code < 300 || w.Header().Get("Location") == "/stacks/local/example/move" {
			t.Errorf("%s signed out: %d", name, w.Code)
		}
		for who, p := range map[string]principal{"viewer": viewer, "deployer": deployer} {
			if w := r.form(p, at, form); w.Code != http.StatusForbidden {
				t.Errorf("%s as %s: %d", name, who, w.Code)
			}
		}
		req := fixtureRequest(http.MethodPost, at, form.Encode())
		req.AddCookie(r.owner.cookie)
		if w := r.serve(req); w.Code != http.StatusForbidden {
			t.Errorf("%s without CSRF: %d", name, w.Code)
		}
		req = fixtureRequest(http.MethodPost, at, form.Encode())
		req.Header.Set("Authorization", "Bearer fixture-token")
		if w := r.serve(req); w.Code != http.StatusForbidden {
			t.Errorf("%s with an API token: %d", name, w.Code)
		}
		if w := r.form(r.owner, "/web/stacks/local/other/move/"+name, form); w.Code != http.StatusNotFound {
			t.Errorf("%s of another stack: %d", name, w.Code)
		}
	}
	if r.last().ID != "" || r.old.appliesNow() != 0 {
		t.Error("a refused request started the move")
	}
	for _, at := range []string{"/stacks/local/example/move", moveAt, "/api/stacks/local/example/move"} {
		if w := r.serve(fixtureRequest(http.MethodGet, at, "")); w.Code == http.StatusOK {
			t.Errorf("%s signed out: %d", at, w.Code)
		}
		if w := r.serve(r.as(viewer, false, http.MethodGet, strings.Replace(at, "example", "other", 1))); w.Code != http.StatusNotFound {
			t.Errorf("%s of another stack: %d", at, w.Code)
		}
	}
	if page := r.serve(r.as(viewer, false, http.MethodGet, "/stacks/local/example/move")); page.Code != http.StatusOK || strings.Contains(page.Body.String(), "<form method=\"post\" action=\"/web/stacks") {
		t.Errorf("a viewer's page: %d", page.Code)
	}
	r.start()
	r.until("done", func() bool { return r.last().State == moves.Done })
	if page := r.serve(r.as(viewer, false, http.MethodGet, r.at()+"/move")).Body.String(); !strings.Contains(page, "Moved") || strings.Contains(page, "move/return") {
		t.Error("a viewer does not see the move, or may return")
	}
}
