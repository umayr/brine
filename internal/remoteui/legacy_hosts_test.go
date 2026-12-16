package remoteui

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/targetregistry"
)

// An old registry file with a synthetic SSH entry must list that entry as an
// unsupported, action-free host next to ordinary paired targets.
func TestOldSSHRegistryEntryIsListedUnsupportedWithoutActions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "registry")
	reg, err := targetregistry.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	paired := pairedRecord(t)
	if err := reg.Add(paired, paired); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "targets.json"))
	if err != nil {
		t.Fatal(err)
	}
	old := "{\n  \"version\": 2,\n  \"targets\": [\n    {\n      \"id\": \"old-ssh\",\n      \"revision\": 1,\n      \"host\": \"host.example\",\n      \"port\": 22,\n      \"user\": \"operator\",\n      \"key_path\": \"/home/operator/.ssh/id_ed25519\",\n      \"host_public_key\": \"fake\",\n      \"host_key_sha256\": \"fake\",\n      \"agent_installation_id\": \"fake\",\n      \"engine_id\": \"fake\",\n      \"remote_socket\": \"/run/agent.sock\",\n      \"agent_public_key\": \"fake\",\n      \"agent_fingerprint\": \"fake\",\n      \"engine_kind\": \"docker\",\n      \"engine_socket\": \"unix:///run/docker.sock\",\n      \"daemon_id\": \"fake\",\n      \"generation\": 1,\n      \"reveal_key_fingerprint\": \"fake\"\n    },"
	body := strings.Replace(string(b), "{\n  \"version\": 2,\n  \"targets\": [", old, 1)
	if body == string(b) {
		t.Fatal("fixture substitution failed")
	}
	if err := os.WriteFile(filepath.Join(dir, "targets.json"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	backend, err := NewReadBackend(reg, registryDeadlineProvider{reg})
	if err != nil {
		t.Fatal(err)
	}
	hosts, err := backend.Hosts(context.Background())
	if err != nil || len(hosts) != 2 {
		t.Fatalf("hosts: %+v %v", hosts, err)
	}
	if hosts[0].ID != paired.ID || hosts[0].Legacy || hosts[1].ID != "old-ssh" || !hosts[1].Legacy || hosts[1].Tone() != "warn" {
		t.Fatalf("hosts: %+v", hosts)
	}
	// The page shows the old entry without any link or form for it.
	a, _, _, cookie, _ := setup(t)
	reads, err := New(backend, a)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/remote", nil)
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	reads.Protected().ServeHTTP(w, req)
	page := w.Body.String()
	i := strings.Index(page, "old-ssh")
	if w.Code != 200 || i < 0 {
		t.Fatalf("status %d", w.Code)
	}
	section := page[i:]
	if j := strings.Index(section, "</section>"); j >= 0 {
		section = section[:j]
	}
	for _, banned := range []string{"<a ", "<form", "/remote/inventory", "/remote/deployment", "/remote/forget"} {
		if strings.Contains(section, banned) {
			t.Fatalf("old SSH entry offers %q: %s", banned, section)
		}
	}
	if !strings.Contains(section, "no longer supported") {
		t.Fatalf("missing explanation: %s", section)
	}
	// It is not a usable target: opening it is denied by the registry.
	if _, lease, err := reg.AcquireRead(context.Background(), "old-ssh"); err == nil || lease != nil {
		t.Fatal("old SSH entry can be leased")
	}
}
