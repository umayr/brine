package importer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// Compose restart: true is imported as onReplace, with a comment on where Dill
// differs. An owner's consumer keeps the recreate it always has.
func TestDependsOnRestart(t *testing.T) {
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Convert(strings.NewReader(`services:
  vpn: {image: v}
  db: {image: d}
  cache: {image: c}
  queue: {image: q}
  app:
    image: a
    network_mode: service:vpn
    depends_on:
      vpn: {condition: service_started, restart: true}
  web:
    image: w
    depends_on:
      db: {condition: service_started, restart: true}
      cache: {condition: service_started, restart: true, required: false}
      queue: {condition: service_started, restart: false}
`), schema)
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		`new Dependency { service = "db"; condition = "started"; onReplace = "restart" }`,
		`new Dependency { service = "cache"; condition = "started"; required = false; onReplace = "restart" }`,
		`new Dependency { service = "queue"; condition = "started" }`,
		`new Dependency { service = "vpn"; condition = "started"; onReplace = "recreate" }`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	// One comment for each edge that had restart: true.
	if got := strings.Count(text, "// Compose restart: true"); got != 3 {
		t.Errorf("%d comments:\n%s", got, text)
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable; skipping evaluation of generated module")
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("generated module failed to load: %v\n%s", err, out)
	}
	web, app := cfg.Services["web"], cfg.Services["app"]
	if web.Policies["db"].OnReplace != "restart" || web.Policies["queue"].OnReplace != "" || app.Policies["vpn"].OnReplace != "recreate" {
		t.Fatalf("policies: web %+v, app %+v", web.Policies, app.Policies)
	}
}
