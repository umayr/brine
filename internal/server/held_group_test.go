package server

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/groups"
	"github.com/umayr/brine/internal/testutil"
)

// A followed log goes on after its request, so a stack taken out of a group ends
// what people with a line for the group have open. A stack put in ends nothing.
func TestAStackOutOfAGroupEndsWhatItsPeopleHaveOpen(t *testing.T) {
	f := newHeldFixture(t)
	for _, way := range []string{"saved without it", "deleted", "changed without a save"} {
		group, err := f.s.groups.Save(groups.Group{Name: way, Stacks: []groups.Member{member(f.mine)}})
		testutil.OK(t, err)
		name := "gina" + strconv.Itoa(len(way))
		p := f.held(t, name, auth.Line{Group: group.ID, Level: auth.LevelView})
		// stream opens one, has change done and says whether that ended it.
		stream := func(wait time.Duration, change func()) (ended bool) {
			r := f.as(p, false, http.MethodGet, "/web/stacks/local/"+heldMine+"/logs")
			reached := false
			f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				reached = true
				testutil.OK(t, r.Context().Err())
				change()
				select {
				case <-r.Context().Done():
					ended = true
				case <-time.After(wait):
				}
			})).ServeHTTP(discard{}, r)
			if !reached {
				t.Fatal(way, "the stream was not admitted")
			}
			return ended
		}
		put := func(body string) {
			t.Helper()
			w := f.do(jsonAs(f.classFixture, f.owner, true, http.MethodPut, "/api/groups/"+group.ID, body), nil)
			if w.Code != http.StatusOK {
				t.Fatal(way, w.Code, w.Body)
			}
		}
		if stream(50*time.Millisecond, func() {
			put(fmt.Sprintf(`{"name":%q,"version":%d,"stacks":["local/%s","local/%s"]}`, way, group.Version, heldMine, heldOther))
		}) {
			t.Fatal(way, "a stack put in ended the stream")
		}
		version := group.Version + 1
		if !stream(5*time.Second, func() {
			switch way {
			case "saved without it":
				put(fmt.Sprintf(`{"name":%q,"version":%d,"stacks":["local/%s"]}`, way, version, heldOther))
			case "deleted":
				w := f.postAs(f.owner, "/settings/groups/"+group.ID+"/delete", url.Values{"version": {strconv.Itoa(version)}})
				if w.Code >= 400 {
					t.Fatal(w.Code, w.Body)
				}
			default:
				// As a new name of a host does to a group of the settings file.
				_, err := f.s.groups.Save(groups.Group{ID: group.ID, Name: way, Version: version, Stacks: []groups.Member{}})
				testutil.OK(t, err)
				f.authn.GroupsChanged()
			}
		}) {
			t.Error(way, "the stream stayed open")
		}
		if got := f.status(p, "/stacks"); got == http.StatusOK {
			t.Error(way, "the session stayed")
		}
	}
}
