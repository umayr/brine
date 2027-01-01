package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/testutil"
)

func TestFoundationRequestsAreChecked(t *testing.T) {
	t.Parallel()
	f := withStack(t)
	for _, name := range []string{"db", "alone"} {
		testutil.Create(t, f.s.Stacks, name, "// "+sourceSentinel+"\n")
	}
	owner := f.owner
	deployer := f.session(t, "sso:deployer", auth.RoleDeployer)
	viewer := f.session(t, "sso:viewer", auth.RoleViewer)
	token := f.token(t, "ci", auth.RoleOwner)
	good := `{"stacks":["local/web","local/db"]}`
	tokened := withToken(token, http.MethodPut, "/api/foundations")
	tokened.Body, tokened.ContentLength = io.NopCloser(strings.NewReader(good)), int64(len(good))
	tokened.Header.Set("Content-Type", "application/json")
	for name, r := range map[string]*http.Request{
		"signed out":                fixtureRequest(http.MethodPut, "/api/foundations", good),
		"viewer":                    jsonAs(f, viewer, true, http.MethodPut, "/api/foundations", good),
		"deployer":                  jsonAs(f, deployer, true, http.MethodPut, "/api/foundations", good),
		"no CSRF":                   jsonAs(f, owner, false, http.MethodPut, "/api/foundations", good),
		"a token":                   tokened,
		"a stack that is not there": jsonAs(f, owner, true, http.MethodPut, "/api/foundations", `{"stacks":["local/gone"]}`),
		"a duplicate stack":         jsonAs(f, owner, true, http.MethodPut, "/api/foundations", `{"stacks":["local/web","local/web"]}`),
	} {
		if w := f.send(r); w.Code < 300 {
			t.Errorf("%s saved foundations: %d", name, w.Code)
		}
	}
	// The API read is a viewer's, as the groups API is; signed out is refused.
	for _, path := range []string{"/api/foundations"} {
		if w := f.send(fixtureRequest(http.MethodGet, path, "")); w.Code != http.StatusUnauthorized {
			t.Errorf("signed out %s: %d", path, w.Code)
		}
		if w := f.send(f.as(viewer, false, http.MethodGet, path)); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"stacks":[]`) {
			t.Errorf("viewer %s: %d %s", path, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/settings/foundations", "/settings/foundations/move"} {
		for name, r := range map[string]*http.Request{
			"viewer":   f.post(viewer, path, url.Values{"stack": {"local/web"}, "to": {"up"}}),
			"deployer": f.post(deployer, path, url.Values{"stack": {"local/web"}, "to": {"up"}}),
			"no CSRF":  f.as(owner, false, http.MethodPost, path),
		} {
			if w := f.send(r); w.Code < 400 {
				t.Errorf("%s %s: %d", name, path, w.Code)
			}
		}
	}
	if w := f.send(f.as(viewer, false, http.MethodGet, "/settings/reliability")); w.Code != http.StatusForbidden {
		t.Errorf("viewer settings page: %d", w.Code)
	}
	// A saved list is in order, read back by the API, and shown as chips.
	w := f.send(jsonAs(f, owner, true, http.MethodPut, "/api/foundations", good))
	var got struct{ Stacks []string }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || strings.Join(got.Stacks, " ") != "local/web local/db" {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	w = f.send(f.as(viewer, false, http.MethodGet, "/api/foundations"))
	got.Stacks = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || strings.Join(got.Stacks, " ") != "local/web local/db" {
		t.Fatalf("read: %d %s", w.Code, w.Body)
	}
	page := f.send(f.as(owner, false, http.MethodGet, "/settings/reliability")).Body.String()
	for _, want := range []string{`id="foundations-row"`, `data-tip="Start first, stop and update last"`, `>web</a>`, `>db</a>`, `Move web up`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Index(page, `>web</a>`) > strings.Index(page, `>db</a>`) {
		t.Error("page does not show the foundations in order")
	}
	// Moving and saving from the page.
	if w := f.send(f.post(owner, "/settings/foundations/move", url.Values{"stack": {"local/db"}, "to": {"up"}})); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Nothing was changed") {
		t.Fatalf("move: %d %s", w.Code, w.Body)
	}
	w = f.send(f.as(viewer, false, http.MethodGet, "/api/foundations"))
	got.Stacks = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || strings.Join(got.Stacks, " ") != "local/db local/web" {
		t.Fatalf("after move: %d %s", w.Code, w.Body)
	}
	if w := f.send(f.post(owner, "/settings/foundations", url.Values{"stack": {"local/alone", "local/web"}})); w.Code != http.StatusOK || strings.Contains(w.Body.String(), "Nothing was changed") {
		t.Fatalf("save form: %d %s", w.Code, w.Body)
	}
	w = f.send(f.as(viewer, false, http.MethodGet, "/api/foundations"))
	got.Stacks = nil
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || strings.Join(got.Stacks, " ") != "local/alone local/web" {
		t.Fatalf("after form: %d %s", w.Code, w.Body)
	}
	if w := f.send(f.as(viewer, false, http.MethodGet, "/settings/reliability")); w.Code != http.StatusForbidden {
		t.Errorf("viewer settings page after: %d", w.Code)
	}
}
