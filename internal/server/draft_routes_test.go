package server

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/umayr/brine/internal/auth"
)

// Every route that evaluates or converts text sent with the request is the
// owner's, whatever the text asks of it: a deployer is refused before any of it
// is read.
func TestRoutesThatEvaluateSentTextAreTheOwners(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	ci := f.token(t, "ci", auth.RoleDeployer)
	text := url.Values{"pkl_content": {"x = 1\n"}, "compose": {"services: {}\n"}, "name": {"new"}, "filecontent": {"x = 1\n"}}
	for _, live := range []string{"", "1"} {
		text.Set("live", live)
		for _, path := range []string{"/web/stacks/local/web/validate", "/web/stacks/local/web/fmt", "/web/compose", "/web/compose/stacks", "/web/stacks"} {
			if w := f.send(f.submit(deployer, path, text)); w.Code != http.StatusForbidden {
				t.Errorf("%s live %q: %d %.200s", path, live, w.Code, w.Body)
			}
		}
	}
	for _, path := range []string{"/api/compose", "/api/stacks"} {
		if w := f.send(withToken(ci, http.MethodPost, path)); w.Code != http.StatusForbidden {
			t.Errorf("%s: %d %.200s", path, w.Code, w.Body)
		}
	}
}
