package web

import (
	"net/http"
	"strings"
	"testing"
)

// The page offers Commit and push only while there is something to commit, and
// says what is not pushed.
func TestGitStackPageShowsWhatIsNotPushed(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	gitAutoDeployStack(t, r)
	page := func() string {
		w := r.do(http.MethodGet, "/stacks/g", r.session, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("page = %d", w.Code)
		}
		return w.Body.String()
	}
	if body := page(); strings.Contains(body, `onclick="reviewPush(`) || strings.Contains(body, "data-git-unpushed") {
		t.Fatal("a clean checkout offers a commit")
	}
	if err := r.store.WriteFile("g", "extra.pkl", "// extra\n"); err != nil {
		t.Fatal(err)
	}
	body := page()
	if !strings.Contains(body, `onclick="reviewPush(`) || !strings.Contains(body, "Not pushed: 1 file.") {
		t.Fatal("an editor's new file is not offered")
	}
}
