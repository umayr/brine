package web

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/testutil"
)

func (r *deployRig) historyTab() string {
	return r.do("GET", "/web/stacks/local/web/host/history", r.session, nil).Body.String()
}

func (r *deployRig) saves(t *testing.T, content string) {
	t.Helper()
	if w := r.do("PUT", "/web/stacks/local/web", r.session, url.Values{"pkl_content": {content}}); w.Code >= 400 {
		t.Fatal(w.Code, w.Body)
	}
}

var (
	entryMark = regexp.MustCompile(`data-version="\d+"|data-host-record="|data-version-(?:deployed|newest)`)
	noteMark  = regexp.MustCompile(`data-versions-note>([^<]*)<`)
)

// entries are the lines of the History tab with their marks, in order.
func entries(body string) string {
	return strings.NewReplacer(`data-version="`, "v", `data-host-record="`, "request", `"`, "", "data-version-", "").Replace(strings.Join(entryMark.FindAllString(body, -1), " "))
}

func notes(body string) (all []string) {
	for _, m := range noteMark.FindAllStringSubmatch(body, -1) {
		all = append(all, m[1])
	}
	return all
}

const notYet = "The files as they are now are not a version yet. The next save, plan or restore keeps them."

// Versions and requests are one list by time, which says what is newest and what
// is deployed.
func TestHistoryTabListsVersionsAndRequests(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	see := func(want string, wantNotes ...string) string {
		t.Helper()
		body := r.historyTab()
		if got := entries(body); got != want || !slices.Equal(notes(body), wantNotes) {
			t.Fatalf("%q %q, want %q %q", got, notes(body), want, wantNotes)
		}
		return body
	}
	see("", notYet)
	// Planning keeps the files it is about to read.
	r.post("/web/stacks/synthetic/web/host/plan", nil)
	see("v1 newest")
	r.saves(t, "// two\n")
	see("v2 newest v1")
	id := requestID(t, r.post("/web/stacks/synthetic/web/host/plan", nil).Body.String())
	if w := r.post("/web/stacks/synthetic/web/host/apply", url.Values{"request": {id}}); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	r.host.Answered = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
	see("request v2 deployed newest v1")
	r.saves(t, "// three\n")
	body := see("v3 newest request v2 deployed v1")
	for _, want := range []string{"Saved", "As Brine first kept it", "1 file changed", `/stacks/synthetic/web/restore?version=2`, "Clear history", "Backups of Brine made before now"} {
		if !strings.Contains(body, want) {
			t.Errorf("the tab lacks %q", want)
		}
	}
	if strings.Contains(body, "/stacks/synthetic/web/restore?version=3") {
		t.Error("Restore is offered for the files as they are")
	}
	_, err := r.store.Update("web", "// four\n")
	testutil.OK(t, err)
	r.post("/web/stacks/synthetic/web/host/plan", nil)
	if body := see("v4 newest v3 request v2 deployed v1"); !strings.Contains(body, "Changed outside Brine") {
		t.Error("the tab does not say that the files were changed outside Brine")
	}
	// What is deployed is only said of a deploy that is known to have worked.
	rec, err := r.svc.Store.Load("web", id)
	testutil.OK(t, err)
	rec.Outcome = "partial"
	testutil.OK(t, r.svc.Store.Save(rec))
	see("v4 newest v3 request v2 v1", "Which version is deployed is unknown.")
}

func TestHistoryTabShowsOlderOnesWhenAsked(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	for i := range historyPage + 5 {
		stack, err := r.store.Get("web")
		testutil.OK(t, err)
		_, err = r.store.Update("web", "// "+strings.Repeat("x", i)+"\n")
		testutil.OK(t, err)
		_, err = r.handler.Versions.KeepNow(t.Context(), stack, history.Version{How: history.API})
		testutil.OK(t, err)
	}
	body := r.historyTab()
	if n := strings.Count(body, `data-version="`); n != historyPage || !strings.Contains(body, "host/history?show=100") {
		t.Fatalf("%d versions", n)
	}
	body = r.do("GET", "/web/stacks/local/web/host/history?show=100", r.session, nil).Body.String()
	if n := strings.Count(body, `data-version="`); n != historyPage+5 || strings.Contains(body, "Show older") {
		t.Fatalf("%d versions of all", n)
	}
}

// A history that is off or cannot be read is said in the tab, and saves go on.
func TestHistoryTabSaysWhyThereAreNoVersions(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	r.saves(t, "// one\n")
	dir := t.TempDir()
	r.handler.Versions = history.Open(t.Context(), dir, r.store, r.handler.Git)
	r.saves(t, "// two\n")
	heads, _ := filepath.Glob(filepath.Join(dir, "history", "web-*", "1", "HEAD"))
	if len(heads) != 1 {
		t.Fatal(heads)
	}
	testutil.OK(t, os.Remove(heads[0]))
	r.saves(t, "// three\n")
	if got := notes(r.historyTab()); !slices.Equal(got, []string{"The versions of the files cannot be read, and none is added until they can. Saves and deploys still work."}) {
		t.Fatal(got)
	}

	old := filepath.Join(t.TempDir(), "git")
	testutil.OK(t, os.WriteFile(old, []byte("#!/bin/sh\necho 'git version 2.30.1'\n"), 0o700))
	r.handler.Git.Binary = old
	r.handler.Versions = history.Open(t.Context(), t.TempDir(), r.store, r.handler.Git)
	r.saves(t, "// four\n")
	body := r.historyTab()
	if got := notes(body); len(got) != 1 || !strings.HasPrefix(got[0], "No versions of the files are kept: ") || !strings.Contains(got[0], "2.36") || strings.Contains(body, "Clear history") {
		t.Fatal(got)
	}
	if content, err := r.store.ReadPkl("web"); err != nil || content != "// four\n" {
		t.Fatal(content, err)
	}
}

// Changes are the lines, against the version before or the files now.
func TestVersionChanges(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	r.saves(t, "// one\n")
	r.saves(t, "// <two>\n")
	see := func(path string, words ...string) {
		t.Helper()
		w := r.do("GET", "/web/stacks/local/web/versions/"+path, r.session, nil)
		for _, word := range words {
			if !strings.Contains(w.Body.String(), word) {
				t.Errorf("%s lacks %q: %d %s", path, word, w.Code, w.Body)
			}
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Error("a version's files may be kept by a browser")
		}
	}
	see("1", "The first version that is kept", "amends")
	see("3", "From version 2 to this one", "// one", "// &lt;two&gt;")
	see("2?against=now", "From this version to the files as they are now", "// one", "// &lt;two&gt;")
	see("4", "Version not found")
	see("x", "Version not found")
}
