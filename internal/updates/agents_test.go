package updates

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/settingsfile"
)

func TestUpgradingAgentsIsOnFromTheStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "update-checks.json")
	c := Open(path, nil)
	if !c.UpgradesAgents() {
		t.Fatal("off at first")
	}
	if err := c.SetUpgradesAgents(false); err != nil {
		t.Fatal(err)
	}
	if c = Open(path, nil); c.UpgradesAgents() {
		t.Fatal("not saved")
	}
	on := true
	c.Fix(settingsfile.Updates{UpgradeAgents: &on})
	if !c.UpgradesAgents() {
		t.Fatal("the file does not win")
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	c = Open(path, nil)
	c.Fix(settingsfile.Updates{UpgradeAgents: &on})
	if c.UpgradesAgents() || c.SetUpgradesAgents(true) == nil {
		t.Fatal("unreadable settings gave permission")
	}
}
