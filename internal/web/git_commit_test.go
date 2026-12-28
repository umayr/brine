package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/testutil"
)

// The page offers Commit and push only while there is something to commit, and
// says what is not pushed.
func TestGitStackPageShowsWhatIsNotPushed(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	page := func() string {
		w := r.do(http.MethodGet, "/stacks/local/g", r.session, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("page = %d", w.Code)
		}
		return w.Body.String()
	}
	if body := page(); strings.Contains(body, " data-review-push>") || strings.Contains(body, "data-git-unpushed") {
		t.Fatal("a clean checkout offers a commit")
	}
	testutil.OK(t, r.store.WriteFile("g", "extra.pkl", "// extra\n"))
	body := page()
	if !strings.Contains(body, " data-review-push>") || !strings.Contains(body, "Not pushed: 1 file.") {
		t.Fatal("an editor's new file is not offered")
	}
}
