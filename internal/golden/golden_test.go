package golden

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The manifest is what consumers read, so it lists every set and no set holds a
// planted secret. Tests that make fixtures plant values containing SENTINEL.
func TestManifest(t *testing.T) {
	root := Root(t)
	raw, err := os.ReadFile(filepath.Join(root, "testdata", "golden", "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Version string
		Sets    []struct{ Name, Contract, Path string }
	}
	if err := json.Unmarshal(raw, &manifest); err != nil || manifest.Version != "dill.golden-manifest/1" {
		t.Fatal("invalid manifest", err)
	}
	listed := map[string]bool{}
	for _, set := range manifest.Sets {
		if set.Name == "" || set.Contract == "" || listed[set.Path] {
			t.Errorf("incomplete or repeated set %+v", set)
		}
		listed[set.Path] = true
		entries, err := os.ReadDir(filepath.Join(root, set.Path))
		if err != nil || len(entries) == 0 {
			t.Errorf("set %s has no fixtures: %v", set.Name, err)
		}
		for _, entry := range entries {
			body, err := os.ReadFile(filepath.Join(root, set.Path, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(body, []byte("SENTINEL")) {
				t.Errorf("%s/%s holds a planted secret", set.Path, entry.Name())
			}
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "testdata", "golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() && !listed["testdata/golden/"+entry.Name()] {
			t.Errorf("testdata/golden/%s is not in the manifest", entry.Name())
		}
	}
}
