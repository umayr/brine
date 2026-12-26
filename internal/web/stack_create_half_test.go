package web

import (
	"net/url"
	"strings"
	"testing"
)

// A file that cannot be written takes the new stack with it, so that the same
// name can be tried again.
func TestCreateLeavesNoStackWhenAFileFails(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	form := url.Values{"name": {"half"}, "filename": {"compose.pkl", "../x"}, "filecontent": {"a = 1\n", "x"}}
	w := r.post("/web/stacks", form)
	if w.Header().Get("HX-Redirect") != "" || !strings.Contains(w.Body.String(), "../x") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if _, err := r.store.Get("half"); err == nil {
		t.Fatal("the half-made stack is still there")
	}
}
