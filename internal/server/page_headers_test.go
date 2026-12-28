package server

import (
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Every answer says what a browser may do with it, and only a page of Brine
// lets scripts written in it run: its own, by a mark no other answer has.
func TestAnswersLimitTheBrowser(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t)
	inline := regexp.MustCompile(`<script(?: type="module")?(?: nonce="([^"]*)")?>`)
	nonces := map[string]bool{}
	for path, as := range map[string]*principal{
		"/": &f.owner, "/stacks": &f.owner, "/resources/images": &f.owner, "/settings/git": &f.owner, // pages
		"/login": nil, "/login/oidc": nil, "/api/v1/stacks": nil, "/stacks/local/none": &f.owner, "/static/ui.js": nil,
	} {
		w := f.get(path, as)
		h := w.Header()
		policy := h.Get("Content-Security-Policy")
		for _, want := range []string{"object-src 'none'", "base-uri 'none'", "form-action 'self'", "frame-ancestors 'none'", "default-src 'self'"} {
			if !strings.Contains(policy, want) {
				t.Errorf("%s: policy %q lacks %s", path, policy, want)
			}
		}
		scripts, _, _ := strings.Cut(policy[strings.Index(policy, "script-src"):], ";")
		if strings.Contains(scripts, "unsafe") {
			t.Errorf("%s: %s", path, scripts)
		}
		if h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Frame-Options") != "DENY" || h.Get("Referrer-Policy") == "" {
			t.Errorf("%s: headers %v", path, h)
		}
		for _, script := range inline.FindAllStringSubmatch(w.Body.String(), -1) {
			if script[1] == "" || !strings.Contains(scripts, "'nonce-"+script[1]+"'") {
				t.Errorf("%s: a script the policy %q does not name", path, scripts)
			}
			nonces[path+script[1]] = true
		}
	}
	if len(nonces) < 3 {
		t.Errorf("only %d pages with scripts were read", len(nonces))
	}
	first, second := f.get("/", &f.owner), f.get("/", &f.owner)
	if first.Code != http.StatusOK || first.Header().Get("Content-Security-Policy") == second.Header().Get("Content-Security-Policy") {
		t.Error("two answers share a mark")
	}
}
