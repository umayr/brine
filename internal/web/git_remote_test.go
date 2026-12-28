package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/testutil"
)

// A rewritten remote is taken only by the owner, after a review, and takes no
// deploy with it: not by itself and not by Git auto-deploy.
func TestRewrittenRemoteIsTakenOnlyByTheOwnerAfterReview(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	repo := testutil.Repo(t, r.store, "g")
	git := func(dir string, args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	seed := filepath.Join(t.TempDir(), "seed")
	git(repo, "clone", "-q", git(repo, "remote", "get-url", "origin"), seed)
	git(seed, "commit", "-q", "--amend", "-m", "rewritten")
	git(seed, "push", "-q", "--force", "origin", "HEAD:main")
	head := func() string { return git(repo, "rev-parse", "HEAD") }
	before := head()

	const pull, review, apply = "/web/stacks/local/g/git/pull", "/web/stacks/local/g/git/remote", "/web/stacks/local/g/git/remote/apply"
	if body := r.post(pull, url.Values{}).Body.String(); !strings.Contains(body, "data-git-remote-offer") || !strings.Contains(body, "rewritten") {
		t.Fatalf("pull: %s", body)
	}
	if page := r.do("GET", "/stacks/local/g", r.session, nil).Body.String(); !strings.Contains(page, "data-git-remote-offer") {
		t.Fatal("the stack's page does not offer the remote's version")
	}
	if _, err := r.handler.Deploys.AutoDeployGit(context.Background(), "g"); !errors.Is(err, gitpkg.ErrDiverged) || head() != before || r.host.Applies != 0 {
		t.Fatalf("auto-deploy: %v (applies %d)", err, r.host.Applies)
	}

	body := r.post(review, url.Values{}).Body.String()
	token := regexp.MustCompile(`[0-9a-f]{64}`).FindString(body)
	if token == "" || !strings.Contains(body, "Git auto-deploy is turned off") {
		t.Fatalf("review: %s", body)
	}
	noCSRF := map[string]string{"Cookie": r.session["Cookie"]}
	for name, header := range map[string]map[string]string{"token": {"Authorization": "Bearer " + hostsToken}, "no CSRF token": noCSRF, "nobody": nil} {
		for _, path := range []string{review, apply} {
			if w := r.do("POST", path, header, url.Values{"token": {token}}); w.Code == http.StatusOK || head() != before {
				t.Fatalf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	// Without the reviewed token nothing happens, and auto-deploy stays on.
	if body = r.post(apply, url.Values{}).Body.String(); !strings.Contains(body, "not replaced") || head() != before {
		t.Fatalf("unreviewed: %s", body)
	}
	if st, err := r.store.Get("g"); err != nil || !st.Git.AutoDeploy {
		t.Fatalf("auto-deploy turned off by a refusal: %v", err)
	}
	applied := r.post(apply, url.Values{"token": {token}})
	// The page's Git state is read again: the answer removes its own button.
	if got := applied.Header().Get("HX-Trigger"); got != "git-refresh" {
		t.Fatalf("HX-Trigger %q", got)
	}
	if body = applied.Body.String(); !strings.Contains(body, "Nothing was deployed") {
		t.Fatalf("apply: %s", body)
	}
	st, err := r.store.Get("g")
	if err != nil || st.Git.AutoDeploy || st.Git.SyncError != "" || head() != git(seed, "rev-parse", "HEAD") || r.host.Applies != 0 {
		t.Fatalf("after: %+v %v (applies %d)", st.Git, err, r.host.Applies)
	}
}
