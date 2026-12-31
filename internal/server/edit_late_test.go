package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/testutil"
)

// lateWrite is one write of an Edit person, and how to tell that it happened.
type lateWrite struct {
	name, method, path string
	// timings are when the loss can come, between the request's admission and its
	// write: while its body is read, while it waits for the stack, for the
	// stack's history, or for the host.
	timings []string
	// kept is the function that waits for the history.
	kept string
	// request is the body and its type, made while the person still has Edit.
	request func(p principal) (string, []byte)
	written func() bool
	undo    func()
}

// until returns when some goroutine is in the function, or fails.
func until(t *testing.T, function string, failed func()) {
	t.Helper()
	stacks := make([]byte, 1<<20)
	for limit := time.Now().Add(10 * time.Second); !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte(function)); {
		if time.Now().After(limit) {
			failed()
			t.Fatal("nothing waits in " + function)
		}
		runtime.Gosched()
	}
}

// holdHistory lets the history of the stack be read and not written.
func (f *heldFixture) holdHistory(t *testing.T) (release func()) {
	t.Helper()
	folders, err := filepath.Glob(filepath.Join(f.dataDir, "history", string(f.mine.ID)+"-*"))
	testutil.OK(t, err)
	if len(folders) != 1 {
		t.Fatal("no history:", folders)
	}
	lock, err := os.OpenFile(filepath.Join(folders[0], "lock"), os.O_RDWR, 0o600)
	testutil.OK(t, err)
	testutil.OK(t, unix.Flock(int(lock.Fd()), unix.LOCK_SH))
	return func() { testutil.OK(t, lock.Close()) }
}

// sendLate sends w and has lose run at timing.
func (f *heldFixture) sendLate(t *testing.T, p principal, w lateWrite, timing string, host *lateHost, lose func()) *httptest.ResponseRecorder {
	t.Helper()
	kind, body := w.request(p)
	var reader io.Reader = bytes.NewReader(body)
	if timing == "reading" {
		reader = &late{before: lose, Reader: reader}
	}
	r := f.as(p, true, w.method, w.path)
	r.Body, r.ContentLength = io.NopCloser(reader), -1
	if kind != "" {
		r.Header.Set("Content-Type", kind)
	}
	var waits string
	var release func()
	switch timing {
	case "reading":
		return f.do(r, nil)
	case "asking the host":
		host.asked = lose
		defer func() { host.asked = nil }()
		return f.do(r, nil)
	case "waiting":
		unlock, err := f.s.Agent.Dill().LockStackContext(context.Background(), f.mine.ID)
		testutil.OK(t, err)
		waits, release = "(*Handler).admitStack(", unlock
	case "keeping":
		waits, release = w.kept, f.holdHistory(t)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.do(r, nil) }()
	until(t, waits, release)
	lose()
	release()
	return <-done
}

// lateHost runs asked before it says what is at a secret's path.
type lateHost struct {
	*secretHost
	asked func()
}

func (h *lateHost) SecretStatus(ctx context.Context, in *agentapi.SecretStatusRequest, opts ...grpc.CallOption) (*agentapi.SecretStatusResponse, error) {
	if h.asked != nil {
		h.asked()
	}
	return h.secretHost.SecretStatus(ctx, in, opts...)
}

// Restore, delete, upload, a typed secret and variables write nothing when the
// line is lowered, or the person disabled, while they are on their way.
func TestNoLateWriteOfAnEditorGoesThrough(t *testing.T) {
	f := newHeldFixture(t)
	host := &lateHost{secretHost: &secretHost{syntheticHost: &syntheticHost{outcome: "succeeded"}}}
	f.s = remake(t, f.s, func(d *Deps) { d.Hosts.Local = host })
	at, pages := "/web/stacks/local/"+heldMine, "/stacks/local/"+heldMine
	form := func(v url.Values) func(principal) (string, []byte) {
		return func(principal) (string, []byte) { return "application/x-www-form-urlencoded", []byte(v.Encode()) }
	}
	// The owner's own saves, which set up and undo.
	owner := func(method, path string, v url.Values) {
		t.Helper()
		if w := f.formAs(f.owner, method, path, strings.NewReader(v.Encode()), method != http.MethodPost); w.Code >= 400 {
			t.Fatalf("the owner's %s %s: %d %s", method, path, w.Code, w.Body)
		}
	}
	two := func() {
		owner(http.MethodPut, at, url.Values{"pkl_content": {"// two\n"}, "active_file": {"compose.pkl"}})
	}
	two()
	variables := func() string {
		return f.get(at+"/variables", &f.owner).Body.String()
	}
	extra := func() { testutil.OK(t, f.stacks.WriteFile(f.mine.ID, "extra.txt", "extra")) }
	extra()
	kept := func() {
		owner(http.MethodPost, pages+"/variables", url.Values{"action": {"save"}, "name": {"KEPT"}, "value": {"kept"}})
	}
	kept()
	revision := func() int64 {
		t.Helper()
		snapshot, err := f.s.secrets.Store.Load(f.mine.ID)
		testutil.OK(t, err)
		return snapshot.Revision
	}
	seen := regexp.MustCompile(`name="seen" value="([^"]*)"`)
	// What a restore records before it writes, so that the next deploy shows a plan.
	mark := func() string {
		st, err := f.stacks.Get(f.mine.ID)
		testutil.OK(t, err)
		recorded, err := json.Marshal(st.Agent)
		testutil.OK(t, err)
		return string(recorded)
	}
	writes := []lateWrite{
		{name: "restore", method: http.MethodPost, path: pages + "/restore", timings: []string{"reading", "waiting", "keeping"}, kept: "(*History).Keep(",
			request: func(p principal) (string, []byte) {
				review := f.get(pages+"/restore?version=1", &p)
				found := seen.FindStringSubmatch(review.Body.String())
				if found == nil {
					t.Fatalf("no review: %d %s", review.Code, review.Body)
				}
				return form(url.Values{"version": {"1"}, "seen": {found[1]}})(p)
			},
			written: func() bool { return f.file(t, "compose.pkl") != "// two\n" },
			undo:    two},
		{name: "delete of a file", method: http.MethodDelete, path: at + "/files/extra.txt", timings: []string{"waiting", "keeping"}, kept: "(*History).Saving(",
			request: func(principal) (string, []byte) { return "", nil },
			written: func() bool { return f.file(t, "extra.txt") != "extra" },
			undo:    extra},
		{name: "upload", method: http.MethodPost, path: at + "/files/upload", timings: []string{"reading", "waiting", "keeping"}, kept: "(*History).Saving(",
			request: func(principal) (string, []byte) {
				var body bytes.Buffer
				parts := multipart.NewWriter(&body)
				part, err := parts.CreateFormFile("file", "up.txt")
				testutil.OK(t, err)
				_, err = part.Write([]byte("up"))
				testutil.OK(t, err)
				testutil.OK(t, parts.Close())
				return parts.FormDataContentType(), body.Bytes()
			},
			written: func() bool { return f.file(t, "up.txt") != "(none)" },
			undo:    func() { testutil.OK(t, f.stacks.DeleteFile(f.mine.ID, "up.txt")) }},
		{name: "typed secret", method: http.MethodPost, path: pages + "/managed-secrets/typed", timings: []string{"reading", "waiting", "asking the host"},
			request: func(p principal) (string, []byte) {
				return form(url.Values{"revision": {strconv.FormatInt(revision(), 10)}, "action": {"save"}, "name": {"db-password"}, "value": {"late"}})(p)
			},
			written: func() bool {
				host.mu.Lock()
				defer host.mu.Unlock()
				return len(host.values) > 0
			},
			undo: func() {
				host.mu.Lock()
				defer host.mu.Unlock()
				host.values = nil
			}},
		{name: "setting a variable", method: http.MethodPost, path: pages + "/variables", timings: []string{"reading"},
			request: form(url.Values{"action": {"save"}, "name": {"LATE"}, "value": {"late"}}),
			written: func() bool { return strings.Contains(variables(), "LATE") },
			undo: func() {
				owner(http.MethodPost, pages+"/variables", url.Values{"action": {"delete"}, "name": {"LATE"}})
			}},
		{name: "deleting a variable", method: http.MethodPost, path: pages + "/variables", timings: []string{"reading"},
			request: form(url.Values{"action": {"delete"}, "name": {"KEPT"}}),
			written: func() bool { return !strings.Contains(variables(), "KEPT") },
			undo:    kept},
	}
	view, line := auth.Line{All: true, Level: auth.LevelView}, stackLine(f.mine, auth.LevelEdit)
	named := 0
	for _, write := range writes {
		for _, timing := range write.timings {
			// First with nothing lost, which has to write.
			for _, loss := range []string{"", "lowered", "disabled"} {
				for _, person := range []string{"held", "raised"} {
					if loss == "" && person == "raised" {
						continue
					}
					named++
					name, lines := "slow"+strconv.Itoa(named), []auth.Line{line}
					if person == "raised" {
						lines = []auth.Line{view, line}
					}
					p := f.held(t, name, lines...)
					lose := func() {
						switch loss {
						case "lowered":
							lowered := slices.Clone(lines)
							lowered[len(lowered)-1].Level = auth.LevelDeploy
							f.give(t, name, lowered...)
						case "disabled":
							f.disable(t, name)
						}
					}
					versions, err := f.s.versions.List(context.Background(), f.mine, 0, 200)
					testutil.OK(t, err)
					at, held := revision(), mark()
					w := f.sendLate(t, p, write, timing, host, lose)
					what := strings.Join([]string{write.name, timing, person, loss}, ", ")
					if loss == "" {
						if !write.written() {
							t.Fatalf("%s: nothing was written: %d %.300s", what, w.Code, w.Body)
						}
						write.undo()
						continue
					}
					if write.written() {
						t.Errorf("%s: written: %d %.300s", what, w.Code, w.Body)
						write.undo()
					}
					after, err := f.s.versions.List(context.Background(), f.mine, 0, 200)
					testutil.OK(t, err)
					// A save keeps what it finds changed outside Brine before it
					// waits; nothing is kept as theirs.
					for _, v := range after[:len(after)-len(versions)] {
						if v.How != history.Outside || v.By != "" {
							t.Errorf("%s: kept a version %+v", what, v)
						}
					}
					if now := mark(); now != held {
						t.Errorf("%s: the mark of a restore: %s, then %s", what, held, now)
					}
					if revision() != at {
						t.Errorf("%s: secrets revision %d, then %d", what, at, revision())
					}
				}
			}
		}
	}
}

// Variables are asked about again after they were waited for, also where the
// session goes on: a line for a group covers nothing once the groups cannot be
// read.
func TestAVariableIsNotSavedWhenTheGroupsGoUnreadOnTheWay(t *testing.T) {
	f := newHeldFixture(t)
	group, err := f.s.groups.Save(groups.Group{Name: "team", Stacks: []groups.Member{member(f.mine)}})
	testutil.OK(t, err)
	p := f.held(t, "gina", auth.Line{Group: group.ID, Level: auth.LevelEdit})
	file := filepath.Join(f.dataDir, "groups.json")
	read, err := os.ReadFile(file)
	testutil.OK(t, err)
	release, err := f.s.Agent.Dill().Variables.ReadLease(context.Background())
	testutil.OK(t, err)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- f.postAs(p, "/stacks/local/"+heldMine+"/variables", url.Values{"action": {"save"}, "name": {"LATE"}, "value": {"late"}})
	}()
	until(t, "(*Store).ReadLease(", release)
	testutil.Write(t, file, "not json")
	release()
	w := <-done
	_, local, err := f.s.Agent.Dill().Variables.Snapshot(f.mine.ID)
	testutil.OK(t, err)
	testutil.OK(t, os.WriteFile(file, read, 0o600))
	if _, written := local["LATE"]; written || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Not saved") {
		t.Errorf("written %v: %d %s", written, w.Code, w.Body)
	}
}
