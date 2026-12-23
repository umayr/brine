package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
)

// A stand-in for Pkl: a draft that says BAD does not evaluate, and one that says
// SLOW takes a moment.
const liveFakePkl = `#!/bin/sh
for last; do :; done
if grep -q SLOW "$last"; then touch "$0.started"; sleep 2; fi
if grep -q BAD "$last"; then
	printf '–– Pkl Error ––\nBad value.\n\nat config (file://%s, line 2)\n' "$last" >&2
	exit 1
fi
echo '{"config":{"name":"test","engine":"docker","services":{"web":{"image":"busybox"}}}}'
`

type readOnlyGitStore struct{ *store.FSStore }

func (s readOnlyGitStore) Get(name string) (*store.Stack, error) {
	stack, err := s.FSStore.Get(name)
	if err == nil {
		stack.Git = &store.GitSource{ReadOnly: true}
	}
	return stack, err
}

func TestLiveCheck(t *testing.T) {
	st, err := store.NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = st.Create("test", "saved"); err != nil {
		t.Fatal(err)
	}
	if err = st.WriteFile("test", "other.pkl", "other"); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "pkl")
	if err := os.WriteFile(bin, []byte(liveFakePkl), 0o700); err != nil {
		t.Fatal(err)
	}
	runner := dill.New()
	runner.ResolveStack = func(string) (string, error) { return "test", nil }
	runner.InProcess = &host.ValidateOptions{PklPath: bin, PklCacheDir: t.TempDir()}
	h := &Handler{store: st, agent: agent.NewLocalAgent(nil, runner)}
	request := func(h *Handler, values url.Values) *httptest.ResponseRecorder {
		values.Set("live", "1")
		r := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		route := chi.NewRouteContext()
		route.URLParams.Add("name", "test")
		r = r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, route))
		w := httptest.NewRecorder()
		h.stackValidate(w, r)
		return w
	}
	answer := func(w *httptest.ResponseRecorder) (got liveAnswer) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%d %s %v", w.Code, w.Body, err)
		}
		return got
	}

	if got := answer(request(h, url.Values{"pkl_content": {"fine"}, "active_file": {"compose.pkl"}})); got.Verdict != dill.VerdictClean {
		t.Fatalf("a good draft: %+v", got)
	}
	got := answer(request(h, url.Values{"pkl_content": {"BAD"}}))
	if got.Verdict != dill.VerdictInvalid || len(got.Problems) != 1 || got.Problems[0].Line != 2 || got.Problems[0].File != "" {
		t.Fatalf("a bad draft: %+v", got)
	}

	for name, values := range map[string]url.Values{
		"another file":  {"pkl_content": {"x"}, "active_file": {"other.pkl"}},
		"a nested file": {"pkl_content": {"x"}, "active_file": {"modules/nested.pkl"}},
		"no draft":      {"active_file": {"compose.pkl"}},
	} {
		if w := request(h, values); w.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	readOnly := &Handler{store: readOnlyGitStore{st}, agent: h.agent}
	if w := request(readOnly, url.Values{"pkl_content": {"x"}}); w.Code != http.StatusForbidden {
		t.Errorf("a read-only stack: %d %s", w.Code, w.Body)
	}

	// A check that could not run is not a clean one.
	unavailable := dill.New()
	unavailable.ResolveStack = runner.ResolveStack
	broken := &Handler{store: st, agent: agent.NewLocalAgent(nil, unavailable)}
	if got := answer(request(broken, url.Values{"pkl_content": {"fine"}})); got.Verdict != dill.VerdictUnchecked || got.Message == "" {
		t.Errorf("without Dill: %+v", got)
	}

	// The stack is free while Dill is evaluating, and its folder is not written in.
	done := make(chan *httptest.ResponseRecorder)
	go func() { done <- request(h, url.Values{"pkl_content": {"SLOW"}}) }()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(bin + ".started"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Pkl was never started")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	unlock, err := runner.LockStackContext(ctx, "test")
	if err != nil {
		t.Fatal("the lock is held while the draft is evaluated:", err)
	}
	unlock()
	stack, err := st.Get("test")
	if err != nil {
		t.Fatal(err)
	}
	if written, _ := filepath.Glob(filepath.Join(filepath.Dir(stack.PklPath), "dill-validate-*")); len(written) != 0 {
		t.Errorf("written in the stack's folder: %v", written)
	}
	if got := answer(<-done); got.Verdict != dill.VerdictClean {
		t.Errorf("the slow draft: %+v", got)
	}
}
