package web

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/secretbroker"
)

// removeDigest is the review digest the removal form carries.
func (r *migrationRig) removeDigest() string {
	r.t.Helper()
	body := r.do("GET", "/web/stacks/"+r.stack+"/broker-migration", nil, true).Body.String()
	i := strings.Index(body, `action="/web/stacks/`+r.stack+`/broker/remove"`)
	if i < 0 {
		return "none"
	}
	const marker = `name="review" value="`
	j := strings.Index(body[i:], marker)
	if j < 0 {
		return "none"
	}
	rest := body[i+j+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

func (r *migrationRig) remove(review, confirm string, cookie bool) string {
	r.t.Helper()
	return r.removeResponse(review, confirm, cookie).Body.String()
}

func (r *migrationRig) removeResponse(review, confirm string, cookie bool) *httptest.ResponseRecorder {
	r.t.Helper()
	form := url.Values{"review": {review}, "confirm": {confirm}}
	if cookie {
		form.Set("_csrf", r.csrf())
	}
	return r.do("POST", "/web/stacks/"+r.stack+"/broker/remove", form, cookie)
}

func TestBrokerStackRemovalReviewsThenRemoves(t *testing.T) {
	// A local file reference blocks the migration, so removal is the way out.
	rig := newMigrationRig(t, true, secretbroker.ProviderLocal)
	page := rig.do("GET", "/stacks/demo", nil, true).Body.String()
	if !strings.Contains(page, "Migrate or remove it from the Variables tab") {
		t.Fatal("Delete is not disabled with the reason on a protected stack")
	}
	review := rig.do("GET", "/web/stacks/demo/broker-migration", nil, true).Body.String()
	if strings.Contains(review, `action="/web/stacks/demo/broker/migrate"`) || !strings.Contains(review, `action="/web/stacks/demo/broker/remove"`) || !strings.Contains(review, "would remove demo_web") {
		t.Fatalf("a blocked stack is not offered removal: %s", review)
	}
	if rig.wasRemoved() {
		t.Fatal("the review removed containers")
	}
	digest := rig.removeDigest()
	if got := rig.remove(digest, "dem", true); !strings.Contains(got, "Type the stack name exactly") || rig.wasRemoved() {
		t.Fatalf("a wrong name was accepted: %s", got)
	}
	if got := rig.remove("0000", "demo", true); !strings.Contains(got, "review changed") || rig.wasRemoved() {
		t.Fatalf("a wrong digest was accepted: %s", got)
	}
	resp := rig.removeResponse(digest, "demo", true)
	got := resp.Body.String()
	if resp.Header().Get("HX-Redirect") != "/stacks" {
		t.Fatalf("a removal does not leave the dead stack's page: %v", resp.Header())
	}
	if !strings.Contains(got, "Removed.") || !strings.Contains(got, `<a href="/stacks">Back to stacks</a>`) || !rig.wasRemoved() {
		t.Fatalf("removal did not finish: %s", got)
	}
	if _, err := rig.h.store.Get("demo"); err == nil {
		t.Fatal("the stack was not deleted")
	}
	if !rig.records.Migrated(rig.scope.RegistrationID) {
		t.Fatal("the registration is still live after removal")
	}
	if protected, err := rig.svc.Protected("demo"); err != nil || protected {
		t.Fatalf("a removed stack still counts as protected: %v %v", protected, err)
	}
}

func TestBrokerStackRemovalRefusals(t *testing.T) {
	t.Run("the migration digest cannot confirm a removal", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		if got := rig.remove(rig.digest(), "demo", true); !strings.Contains(got, "review changed") || rig.wasRemoved() {
			t.Fatalf("migration digest confirmed a removal: %s", got)
		}
	})
	t.Run("no session", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		digest := rig.removeDigest()
		w := rig.do("POST", "/web/stacks/demo/broker/remove", url.Values{"review": {digest}, "confirm": {"demo"}}, false)
		if w.Code == 200 || rig.wasRemoved() {
			t.Fatalf("unauthenticated removal got %d", w.Code)
		}
	})
	t.Run("missing CSRF", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		w := rig.do("POST", "/web/stacks/demo/broker/remove", url.Values{"review": {rig.removeDigest()}, "confirm": {"demo"}}, true)
		if w.Code == 200 || rig.wasRemoved() {
			t.Fatalf("a removal without CSRF got %d", w.Code)
		}
	})
	t.Run("extra fields", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		w := rig.do("POST", "/web/stacks/demo/broker/remove", url.Values{"_csrf": {rig.csrf()}, "review": {rig.removeDigest()}, "confirm": {"demo"}, "force": {"1"}}, true)
		if w.Code != 400 || rig.wasRemoved() {
			t.Fatalf("an unknown field got %d", w.Code)
		}
	})
	t.Run("unregistered stack", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		if _, err := rig.h.store.Create("other", "config {}\n"); err != nil {
			t.Fatal(err)
		}
		w := rig.do("POST", "/web/stacks/other/broker/remove", url.Values{"_csrf": {rig.csrf()}, "review": {"x"}, "confirm": {"other"}}, true)
		if w.Code != 404 || rig.wasRemoved() {
			t.Fatalf("an unregistered stack got %d", w.Code)
		}
		if _, err := rig.h.store.Get("other"); err != nil {
			t.Fatal("an unregistered stack was deleted")
		}
	})
	t.Run("a failed removal keeps the stack and the protection", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		if err := os.WriteFile(filepath.Join(filepath.Dir(rig.removed), "stuck"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		got := rig.remove(rig.removeDigest(), "demo", true)
		if !strings.Contains(got, "stack was kept") || rig.records.Migrated(rig.scope.RegistrationID) {
			t.Fatalf("a failed removal went on: %s", got)
		}
		if _, err := rig.h.store.Get("demo"); err != nil {
			t.Fatal("the stack was deleted after a failed removal")
		}
		if protected, _ := rig.svc.Protected("demo"); !protected {
			t.Fatal("the stack was unprotected after a failed removal")
		}
	})
	t.Run("unreadable records keep the protection", func(t *testing.T) {
		rig := newMigrationRig(t, true, secretbroker.ProviderVault)
		digest := rig.removeDigest()
		if err := os.WriteFile(filepath.Join(rig.data, "broker-migrated.json"), []byte("{broken"), 0600); err != nil {
			t.Fatal(err)
		}
		got := rig.remove(digest, "demo", true)
		if strings.Contains(got, "Removed.") {
			t.Fatalf("removal reported success with unreadable records: %s", got)
		}
		if _, err := rig.h.store.Get("demo"); err != nil {
			t.Fatal("the stack was deleted though the removal was not recorded")
		}
		if protected, _ := rig.svc.Protected("demo"); !protected {
			t.Fatal("unreadable records unprotected the stack")
		}
	})
}
