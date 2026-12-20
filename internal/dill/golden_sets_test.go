package dill

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A new set in Dill's manifest needs a decoder test, or a reason not to have
// one. The sets still read here or by the agent client, the broker and the
// served-project tests are kept vendored; cli has no decoder since the runner
// was removed, and stays only because the manifest lists it.
func TestGoldenManifestSets(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(goldens, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct{ Sets []struct{ Name string } }
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, set := range manifest.Sets {
		got = append(got, set.Name)
	}
	want := []string{"cli", "agent-capabilities", "agent-deploy", "agent-read", "prepared-update", "broker", "serve", "preflight", "operation"}
	if !slices.Equal(got, want) {
		t.Fatalf("golden sets = %v", got)
	}
}
