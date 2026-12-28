package hostdeploy_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/settingsfile"
)

// What the settings file names wins, and what was saved before stays saved.
func TestLimitsOfASettingsFile(t *testing.T) {
	dir := t.TempDir()
	if err := (&hostdeploy.LimitStore{Dir: dir}).Save(hostdeploy.Limits{Processes: 50, FreeDiskGiB: 2}); err != nil {
		t.Fatal(err)
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Skip("Pkl unavailable")
	}
	path := filepath.Join(dir, "settings.pkl")
	if err := os.WriteFile(path, []byte("amends \"brine:settings\"\nlimits { processes = 500; freeDiskGiB = 0 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := settingsfile.Load(t.Context(), pkl, path)
	if err != nil {
		t.Fatal(err)
	}
	store := &hostdeploy.LimitStore{Dir: dir, File: f.Limits}
	if got, err := store.For("h1"); err != nil || got != (hostdeploy.Limits{Processes: 500}) {
		t.Errorf("with the file: %+v %v", got, err)
	}
	if err := store.Save(hostdeploy.Limits{MemoryPercent: 10, Processes: 500}); err != nil {
		t.Fatal(err)
	}
	if got, err := (&hostdeploy.LimitStore{Dir: dir}).For("h1"); err != nil || got != (hostdeploy.Limits{MemoryPercent: 10, Processes: 50, FreeDiskGiB: 2}) {
		t.Errorf("without it again: %+v %v", got, err)
	}
}
