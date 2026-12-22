package server

import (
	"testing"
)

// The routes that take take_over_volumes are the owner's: no member reaches
// them, whatever the body says.
func TestNoMemberReachesATakeOverRoute(t *testing.T) {
	f := newClassFixture(t)
	for _, route := range []string{"up", "update", "update/pull", "job", "goback", "restore-data", "accept-data"} {
		path := "/api/stacks/demo/" + route
		if !f.admits(f.as(f.owner, true, "POST", path)) {
			t.Errorf("%s: the owner is refused", route)
		}
		for role, m := range f.members {
			if f.admits(f.as(m, true, "POST", path)) {
				t.Errorf("%s: a member (%s) is admitted", route, role)
			}
		}
		if f.admits(withToken(f.memberKey, "POST", path)) {
			t.Errorf("%s: a member key is admitted", route)
		}
	}
}
