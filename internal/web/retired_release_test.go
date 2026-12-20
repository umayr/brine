package web

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/store"
)

// boundStack adds a Git stack bound to an old HTTPS target to the rig's store.
func boundStack(t *testing.T, rig *migrationRig) store.RemoteGitPolicy {
	t.Helper()
	fs := rig.h.store.(*store.FSStore)
	repo, err := fs.RepoDir("app")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("config {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := fs.CreateFromGit("app", &store.GitSource{URL: "https://example.invalid/app.git", Branch: "main"}, "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("1", 40)
	p := store.RemoteGitPolicy{Enabled: true, Host: "edge", Target: strings.Repeat("a", 64), Source: st.RemoteGitSource(), Phase: "succeeded", Commit: commit, Seen: commit}
	if err := fs.SwapRemoteGit("app", p.Source, nil, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func releaseForm(t *testing.T, rig *migrationRig) (csrf, review string) {
	t.Helper()
	body := rig.do("GET", "/stacks/app", nil, true).Body.String()
	m := regexp.MustCompile(`action="/web/stacks/app/retired-target/release"[\s\S]*?name="_csrf" value="([^"]+)"><input type="hidden" name="review" value="([^"]+)"`).FindStringSubmatch(body)
	if len(m) != 3 {
		t.Fatalf("no release form: %s", body)
	}
	return m[1], m[2]
}

// A stack bound to an old HTTPS target is not stranded: the owner releases
// the binding with its typed name, and it becomes an ordinary stack on this
// machine. Nothing is deployed, and the binding's history stays in Activity.
func TestReleasingAnOldHTTPSBinding(t *testing.T) {
	rig := newMigrationRig(t, true, secretbroker.ProviderVault)
	bound := boundStack(t, rig)
	page := rig.do("GET", "/stacks/app", nil, true).Body.String()
	for _, want := range []string{"Bound to an old HTTPS target that Brine no longer uses", ">edge</bdi>", "Release the binding"} {
		if !strings.Contains(page, want) {
			t.Fatalf("stack page lacks %q", want)
		}
	}
	csrf, review := releaseForm(t, rig)
	release := func(form url.Values, cookie bool) string {
		return rig.do("POST", "/web/stacks/app/retired-target/release", form, cookie).Body.String()
	}
	stillBound := func(why string) {
		t.Helper()
		if st, _ := rig.h.store.Get("app"); st.RemoteGit == nil || *st.RemoteGit != bound {
			t.Fatalf("%s released the binding", why)
		}
	}
	if w := rig.do("POST", "/web/stacks/app/retired-target/release", url.Values{"confirm": {"app"}, "review": {review}}, false); w.Code == 200 {
		t.Fatal("released without a session")
	}
	stillBound("no session")
	release(url.Values{"confirm": {"app"}, "review": {review}}, true)
	stillBound("no CSRF token")
	if body := release(url.Values{"_csrf": {csrf}, "confirm": {"ap"}, "review": {review}}, true); !strings.Contains(body, "Type the stack name exactly") {
		t.Fatalf("wrong name: %s", body)
	}
	stillBound("a wrong name")
	if body := release(url.Values{"_csrf": {csrf}, "confirm": {"app"}, "review": {strings.Repeat("0", 64)}}, true); !strings.Contains(body, "changed since it was shown") {
		t.Fatalf("stale review: %s", body)
	}
	stillBound("a stale review")
	plans, applies := len(rig.host.planReqs), rig.host.applies
	if body := release(url.Values{"_csrf": {csrf}, "confirm": {"app"}, "review": {review}}, true); !strings.Contains(body, "no longer bound to edge") {
		t.Fatalf("release: %s", body)
	}
	st, err := rig.h.store.Get("app")
	if err != nil || st.RemoteGit != nil || st.RetiredRemoteGit == nil || *st.RetiredRemoteGit != bound {
		t.Fatalf("after release: %+v %v", st, err)
	}
	if len(rig.host.planReqs) != plans || rig.host.applies != applies {
		t.Fatal("releasing planned or deployed")
	}
	if page := rig.do("GET", "/stacks/app", nil, true).Body.String(); strings.Contains(page, `id="stack-retired-target"`) || !strings.Contains(page, `id="stack-released-target"`) {
		t.Fatal("the released stack still shows the binding, or not that it was released")
	}
	records := gitRecords([]*store.Stack{st})
	if len(records) != 1 || !strings.Contains(records[0].Fields[len(records[0].Fields)-2].Value, "released") {
		t.Fatalf("the binding's history is gone: %+v", records)
	}
}
