package web

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/umayr/brine/internal/store"
)

// A stack is made on the host its form names, also beside one of its name, and
// on no host that is not paired.
func TestANewStackIsMadeOnTheHostNamed(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	// Tests name a folder after its stack, so two of one name need their own.
	made := 0
	r.store.SetNewID(func(name string) store.StackID {
		made++
		return store.StackID(name + "-" + strconv.Itoa(made))
	})
	page := r.page("/stacks/new")
	hasAll(t, "new stack", page, `id="local-stack-host"`, `id="git-stack-host"`, `id="compose-stack-host"`, `value="h1"`)
	form := url.Values{"name": {"web"}, "filename": {"compose.pkl"}, "filecontent": {`amends "dill.pkl"`}, "host": {"nowhere"}}
	if w := r.post("/web/stacks", form); w.Header().Get("HX-Redirect") != "" {
		t.Error("made on a host that is not paired", w.Header())
	}
	form.Set("name", "twin")
	form.Set("host", "")
	if w := r.post("/web/stacks", form); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body)
	}
	form.Set("host", "h1")
	if w := r.post("/web/stacks", form); w.Code != http.StatusOK || w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Code, w.Body)
	}
	here, err := r.handler.Stacks.Find("", "twin")
	if err != nil {
		t.Fatal(err)
	}
	there, err := r.handler.Stacks.Find("h1", "twin")
	if err != nil || there.ID == here.ID {
		t.Fatal(there, err)
	}
}

// Brine's own host is offered by the name it has now.
func TestNewStackNamesBrinesOwnHost(t *testing.T) {
	t.Parallel()
	r := newDeployRig(t)
	if w := r.post("/hosts/local/name", url.Values{"name": {"attic"}}); w.Code != http.StatusSeeOther {
		t.Fatal(w.Code, w.Body)
	}
	page := r.page("/stacks/new")
	hasAll(t, "new stack", page, `<option value="">attic</option>`)
	lacks(t, page, "This machine</option>")
}
