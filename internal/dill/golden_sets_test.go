package dill

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A new set in Dill's manifest needs a decoder test, or a reason not to have
// one. Every set is vendored as Dill publishes it. The served-project tests
// read serve and operation; cli, the agent sets, prepared-update and preflight
// lost their decoders with the runner and HTTPS targets, and stay only because
// the manifest lists them.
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
