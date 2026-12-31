//go:build linux || darwin

package server

import (
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

var writeRoutes = flag.Bool("write-routes", false, "write testdata/routes.txt from what the server does now")

// testdata/routes.txt is every route of a Brine with everything on, found by
// asking it: the lowest role that reaches it, whether it refuses a session
// without its CSRF token, and what the methods it does not serve answer, or the
// route that serves them. A change of the code behind the routes must not change it.
func TestTheRoutesStayAsTheyAre(t *testing.T) {
	t.Parallel()
	f := newSSOServer(t, func(c *config.Config) { c.Console, c.Metrics, c.WebhooksEnabled = true, true, true })
	testutil.OK(t, f.s.switches.Turn(switches.CloneWithGit, true))
	sessions := map[string]principal{}
	order := []string{"viewer", "deployer", "owner"}
	for i, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer, auth.RoleOwner} {
		sessions[order[i]] = f.session(t, "sso:"+order[i], role)
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	served := map[string][]string{}
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		served[routePath(pattern)] = append(served[routePath(pattern)], method)
	}

	var got strings.Builder
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		path := routePath(pattern)
		who, csrf := "nobody", "-"
		if f.admits(fixtureRequest(method, path, "")) {
			who = "public"
		} else if at := slices.IndexFunc(order, func(role string) bool { return f.admits(f.as(sessions[role], true, method, path)) }); at >= 0 {
			who = order[at]
			if !f.admits(f.as(sessions[who], false, method, path)) {
				csrf = "csrf"
			}
		}
		var others []string
		for _, m := range methods {
			if slices.Contains(served[path], m) {
				continue
			}
			if rctx := chi.NewRouteContext(); f.s.mux.Match(rctx, m, path) {
				others = append(others, m+":"+rctx.RoutePattern())
				continue
			}
			w := httptest.NewRecorder()
			f.s.router.ServeHTTP(w, f.as(f.owner, true, m, path))
			others = append(others, fmt.Sprintf("%s:%d", m, w.Code))
		}
		fmt.Fprintf(&got, "%s\t%s\t%s\t%s\n", route, who, csrf, strings.Join(others, " "))
	}

	const file = "testdata/routes.txt"
	if *writeRoutes {
		testutil.OK(t, os.WriteFile(file, []byte(got.String()), 0644))
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	was, is := strings.Split(string(want), "\n"), strings.Split(got.String(), "\n")
	for _, line := range was {
		if !slices.Contains(is, line) {
			t.Errorf("gone or changed: %s", line)
		}
	}
	for _, line := range is {
		if !slices.Contains(was, line) {
			t.Errorf("new or changed:  %s", line)
		}
	}
}
