package server

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

// lateWrite is one write of an Edit person, and how to tell that it happened.
type lateWrite struct {
	name, method, path string
	// timings are when the loss can come: while the request waits for the stack,
	// or while its body is read. A delete has no body, and variables take no
	// stack's lock.
	waits, reads bool
	// request is the body and its type, made while the person still has Edit.
	request func(p principal) (string, []byte)
	written func() bool
	undo    func()
}

// sendLate sends w and has lose run between the request's admission and its
// write. waiting holds the stack until the handler waits for it.
func (f *heldFixture) sendLate(t *testing.T, p principal, w lateWrite, waiting bool, lose func()) *httptest.ResponseRecorder {
	t.Helper()
	kind, body := w.request(p)
	var reader io.Reader = bytes.NewReader(body)
	if !waiting {
		reader = &late{before: lose, Reader: reader}
	}
	r := f.as(p, true, w.method, w.path)
	r.Body, r.ContentLength = io.NopCloser(reader), -1
	if kind != "" {
		r.Header.Set("Content-Type", kind)
	}
	if !waiting {
		return f.do(r, nil)
	}
	unlock, err := f.s.Agent.Dill().LockStackContext(context.Background(), f.mine.ID)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.do(r, nil) }()
	stacks := make([]byte, 1<<20)
	for limit := time.Now().Add(10 * time.Second); !bytes.Contains(stacks[:runtime.Stack(stacks, true)], []byte("(*Handler).admitStack(")); {
		if time.Now().After(limit) {
			unlock()
			t.Fatalf("%s did not wait for the stack: %s", w.name, (<-done).Body)
		}
		runtime.Gosched()
	}
	lose()
	unlock()
	return <-done
}

// Restore, delete, upload, a typed secret and variables write nothing when the
// line is lowered, or the person disabled, while they are on their way.
func TestNoLateWriteOfAnEditorGoesThrough(t *testing.T) {
	f := newHeldFixture(t)
	host := &secretHost{syntheticHost: &syntheticHost{outcome: "succeeded"}}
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
	writes := []lateWrite{
		{name: "restore", method: http.MethodPost, path: pages + "/restore", waits: true, reads: true,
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
		{name: "delete of a file", method: http.MethodDelete, path: at + "/files/extra.txt", waits: true,
			request: func(principal) (string, []byte) { return "", nil },
			written: func() bool { return f.file(t, "extra.txt") != "extra" },
			undo:    extra},
		{name: "upload", method: http.MethodPost, path: at + "/files/upload", waits: true, reads: true,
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
		{name: "typed secret", method: http.MethodPost, path: pages + "/managed-secrets/typed", waits: true, reads: true,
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
		{name: "setting a variable", method: http.MethodPost, path: pages + "/variables", reads: true,
			request: form(url.Values{"action": {"save"}, "name": {"LATE"}, "value": {"late"}}),
			written: func() bool { return strings.Contains(variables(), "LATE") },
			undo: func() {
				owner(http.MethodPost, pages+"/variables", url.Values{"action": {"delete"}, "name": {"LATE"}})
			}},
		{name: "deleting a variable", method: http.MethodPost, path: pages + "/variables", reads: true,
			request: form(url.Values{"action": {"delete"}, "name": {"KEPT"}}),
			written: func() bool { return !strings.Contains(variables(), "KEPT") },
			undo:    kept},
	}
	view, line := auth.Line{All: true, Level: auth.LevelView}, stackLine(f.mine, auth.LevelEdit)
	named := 0
	for _, write := range writes {
		for _, waiting := range []bool{false, true} {
			if waiting && !write.waits || !waiting && !write.reads {
				continue
			}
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
					at := revision()
					w := f.sendLate(t, p, write, waiting, lose)
					what := strings.Join([]string{write.name, map[bool]string{true: "waiting", false: "reading"}[waiting], person, loss}, ", ")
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
					if len(after) != len(versions) || revision() != at {
						t.Errorf("%s: %d versions, then %d; secrets revision %d, then %d", what, len(versions), len(after), at, revision())
					}
				}
			}
		}
	}
}
