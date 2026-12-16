package dillserve

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// A dill serve endpoint answering with a dill.operation result, as health or
// status, must be refused.
func TestGoldenOperationResultsRefusedFromDillServe(t *testing.T) {
	paths, err := filepath.Glob("../dill/testdata/dill-0.22.0/operation/*.json")
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var fixture struct {
			Expected json.RawMessage `json:"expected"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Fatal(path, err)
		}
		if fixture.Expected != nil {
			raw = fixture.Expected
		}
		for _, answers := range [][2]string{{string(raw), goodStatus}, {goodHealth, string(raw)}} {
			socket, calls := server(t, answers[0], answers[1])
			c, err := NewLocal(Target{socket, "demo", "docker"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Status(context.Background()); err == nil || calls.Load() == 0 {
				t.Error(filepath.Base(path), "accepted or never read", err)
			}
			c.Close()
		}
	}
}
