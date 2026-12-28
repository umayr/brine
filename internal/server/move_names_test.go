package server

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// namesake makes another stack "example" on host, or says why not.
func (r *moveRig) namesake(host string) error {
	r.s.Stacks.SetNewID(func(string) store.StackID { return "example-2" })
	_, err := r.s.Stacks.CreateFiles(host, "example", "compose.pkl", map[string]string{"compose.pkl": "// synthetic\n"})
	return err
}

func TestAMoveOntoANamesakeIsRefusedBeforeAnything(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	testutil.OK(t, r.namesake("h1"))
	r.form(r.owner, moveAt+"/review", url.Values{"host": {"h1"}})
	st, _ := r.s.Stacks.Get("example")
	var review moves.Review
	r.until("reviewed", func() bool {
		review, _ = r.s.moves.ReviewOf("example", webhookStackID(st))
		return review.ID != "" && len(review.Move.Name) > 0 && review.Refused()
	})
	if page := r.page("/stacks/local/example/move"); !strings.Contains(page, "already has a stack named example") {
		t.Error("the page does not say why")
	}
	if w := r.form(r.owner, moveAt+"/start", url.Values{"review": {review.ID}, "confirm": {"example"}}); w.Code < 400 {
		t.Errorf("start: %d %s", w.Code, w.Body)
	}
	if st, _ = r.s.Stacks.Get("example"); st.Host != "" || r.old.appliesNow() != 0 {
		t.Error("something was done")
	}
}

func TestAMoveKeepsItsNameOnBothHosts(t *testing.T) {
	t.Parallel()
	r := newMoveRig(t)
	r.start()
	r.until("done", func() bool { return r.last().State == moves.Done })
	// The stack left this machine, whose name is then free for another, and
	// the old copy is not returned to while another has it.
	testutil.OK(t, r.namesake(""))
	w := r.form(r.owner, "/web"+r.at()+"/move/return", url.Values{"move": {r.last().ID}, "confirm": {"example"}})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "already has a stack named example") {
		t.Errorf("return: %d %s", w.Code, w.Body)
	}
	if got := r.last(); got.State != moves.Done {
		t.Error("the return began", got.State)
	}
	var exists *store.ExistsError
	if err := r.namesake("h1"); !errors.As(err, &exists) {
		t.Error("a second on the new host:", err)
	}
}
