//go:build linux || darwin

package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/routines"
	"github.com/umayr/brine/internal/webhooks"
)

// A person limited to a stack may not open its routines, and its Backups tab
// does not tell them a routine's name or ID.
func TestBackupsTabNamesNoRoutineToAHeldPerson(t *testing.T) {
	t.Parallel()
	f := newHeldFixture(t)
	saved, err := f.s.routines.Save(routines.Routine{Name: "secret-nightly", Schedule: &webhooks.DailySchedule{At: "03:00", Zone: "UTC"},
		Steps: []routines.Step{{Action: routines.Backup, On: []routines.Target{{Stack: f.mine.ID, Name: f.mine.Name, Identity: webhooks.StackID(f.mine.ID, f.mine.CreatedAt)}}}}})
	if err != nil {
		t.Fatal(err)
	}
	tab := "/web/stacks/local/" + heldMine + "/backups"
	see := func(p principal) string {
		w := f.get(tab, &p)
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	has := func(who, page string, want ...string) {
		for _, text := range want {
			if !strings.Contains(page, text) {
				t.Errorf("%s: no %q in %s", who, text, page)
			}
		}
	}
	has("owner", see(f.owner), `data-backup-line="secret-nightly"`, `data-backup-routine="`+saved.ID+`"`, `<a href="/routines/`+saved.ID+`">secret-nightly</a>`)
	for who, level := range map[string]auth.Level{"vera": auth.LevelView, "dora": auth.LevelDeploy} {
		p := f.held(t, who, stackLine(f.mine, level))
		if code := f.status(p, "/routines/"+saved.ID); code == http.StatusOK {
			t.Fatalf("%s opens the routine", who)
		}
		page := see(p)
		has(who, page, `data-backup-line="Routine"`, `<dt class="stack-break">Routine</dt>`, " 03:00")
		for _, secret := range []string{"secret-nightly", saved.ID, "data-backup-routine"} {
			if strings.Contains(page, secret) {
				t.Errorf("%s: %q in %s", who, secret, page)
			}
		}
	}
}
