package auth

import (
	"net/http/httptest"
	"testing"
)

// Members never reach the Hosts pages or the routes that add and remove hosts.
func TestMembersCannotUseHosts(t *testing.T) {
	for _, role := range []string{"viewer", "operator", "admin"} {
		m := memberRecord{Role: role, Stacks: []string{"media"}}
		for _, tc := range []struct{ method, path string }{
			{"GET", "/hosts"}, {"GET", "/hosts/abc"}, {"POST", "/hosts/join"}, {"POST", "/hosts/abc/revoke"}, {"GET", "/web/hosts/stream"},
			{"GET", "/hosts/abc/containers/def"}, {"GET", "/web/host-groups/abc"}, {"GET", "/web/hosts/abc/containers/def/logs"},
			{"POST", "/web/hosts/abc/containers/def/start"}, {"POST", "/web/hosts/abc/containers/def/stop"}, {"POST", "/web/hosts/abc/containers/def/restart"},
			{"POST", "/web/hosts/abc/images/pull"}, {"POST", "/web/hosts/abc/images/def/remove"}, {"GET", "/web/hosts/abc/summary"}, {"GET", "/web/dashboard/hosts"}, {"GET", "/web/attention/hosts"},
		} {
			if m.permits(httptest.NewRequest(tc.method, tc.path, nil)) {
				t.Errorf("%s was admitted to %s %s", role, tc.method, tc.path)
			}
		}
	}
}

// A member may run whatever the same role may run locally, and nothing is added
// for host stacks: the pages that plan, deploy, cancel and acknowledge on a
// stack's host are out of reach of every member role, and so are the stack's
// target and its deploy history.
func TestMembersCannotUseHostDeploys(t *testing.T) {
	for _, role := range []string{"viewer", "operator", "admin"} {
		m := memberRecord{Role: role, Stacks: []string{"media"}}
		for _, tc := range []struct{ method, path string }{
			{"POST", "/web/stacks/media/host"}, {"POST", "/web/stacks/media/host/plan"}, {"POST", "/web/stacks/media/host/apply"},
			{"POST", "/web/stacks/media/host/cancel"}, {"POST", "/web/stacks/media/host/acknowledge"}, {"POST", "/web/stacks/media/host/fence"},
			{"POST", "/web/stacks/media/host/discard"}, {"GET", "/web/stacks/media/host/status"}, {"GET", "/web/stacks/media/host/history"},
			{"GET", "/web/stacks/media/host/output"}, {"GET", "/web/stacks/media/drift"},
			{"GET", "/web/stacks/media/host/snapshots"},
		} {
			if m.permits(httptest.NewRequest(tc.method, tc.path, nil)) {
				t.Errorf("%s was admitted to %s %s", role, tc.method, tc.path)
			}
		}
	}
}
