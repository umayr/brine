package remoteui

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
)

// Dill's secret tests plant values marked SENTINEL. None may appear in a
// vendored golden, or in what Brine renders from one.
func TestGoldensCarryNoSecretSentinels(t *testing.T) {
	check := func(name, what string, b []byte) {
		if bytes.Contains(b, []byte("SENTINEL")) {
			t.Error(name, "has a secret sentinel in", what)
		}
	}
	files, pages := 0, 0
	err := filepath.WalkDir("../dill/testdata/dill-0.28.1", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		check(path, "the fixture", raw)
		if !strings.HasPrefix(d.Name(), "preview-") {
			return nil
		}
		var fixture struct {
			Stdout json.RawMessage `json:"stdout"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			return err
		}
		result, err := dill.DecodePreflightResult(fixture.Stdout)
		if err != nil {
			t.Error(path, err)
			return nil
		}
		encoded, err := json.Marshal(result)
		if err != nil {
			return err
		}
		check(path, "the decoded result", encoded)
		// Only a succeeded preview reaches the page; see the agentclient test.
		if result.Outcome != "succeeded" {
			return nil
		}
		var page bytes.Buffer
		if err := deploymentView.Execute(&page, deploymentPage{Host: "host", Stack: result.Stack, Plan: result}); err != nil {
			return err
		}
		for _, r := range result.Resources {
			if !strings.Contains(page.String(), r.Kind+" "+r.Name+" · "+r.Presence+" · "+r.Action) {
				t.Error(path, "page does not show the reported resource", r.Name)
			}
		}
		check(path, "the rendered page", page.Bytes())
		pages++
		return nil
	})
	if err != nil || files == 0 || pages == 0 {
		t.Fatal("goldens not scanned", files, pages, err)
	}
}
