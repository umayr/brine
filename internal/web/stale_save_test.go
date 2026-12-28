package web

import (
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// A save says what the editor opened, and one made from content the file no
// longer holds is refused until the person chooses to overwrite it.
func TestSaveFromAStaleEditorIsRefused(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	recipes := testutil.Recipes(t, "")
	r.handler.Recipes = recipes
	testutil.OK(t, r.store.WriteFile("web", "nginx.conf", "one\n"))
	for _, file := range []string{"", "nginx.conf"} {
		name := file
		if name == "" {
			name = "compose.pkl"
		}
		page := r.do("GET", "/stacks/local/web/edit?file="+url.QueryEscape(name), r.session, nil).Body.String()
		found := regexp.MustCompile(`name="base" value="([0-9a-f]{64})"`).FindStringSubmatch(page)
		if found == nil {
			t.Fatal("the editor does not say what it opened")
		}
		opened := found[1]
		testutil.OK(t, r.store.WriteFile("web", name, "from another tab\n"))
		save := func(base, content string) (string, string) {
			w := r.do("PUT", "/web/stacks/local/web", r.session, url.Values{"active_file": {file}, "base": {base}, "pkl_content": {content}})
			return w.Header().Get("HX-Redirect"), w.Body.String()
		}
		read := func() string {
			got, err := r.store.ReadFile("web", name)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		redirect, body := save(opened, "mine\n")
		now := store.ContentHash([]byte("from another tab\n"))
		if redirect != "" || read() != "from another tab\n" || !strings.Contains(body, "Not saved: file changed") ||
			!strings.Contains(body, `data-save-over="`+now+`"`) || !strings.Contains(body, "Load the new one") {
			t.Fatalf("%s: stale save: %q %q %s", name, redirect, read(), body)
		}
		// Overwrite.
		if redirect, body := save(now, "mine\n"); redirect == "" || read() != "mine\n" {
			t.Fatalf("%s: save over: %s", name, body)
		}
		// A repeat whose first answer was lost is not a conflict.
		if redirect, body := save(now, "mine\n"); redirect == "" {
			t.Fatalf("%s: repeat: %s", name, body)
		}
	}
}
