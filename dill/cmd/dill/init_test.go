package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/schema"
)

// The starter file must work outside a checkout: it amends the published
// package, and the schema accepts it. The local schema stands in for the
// package here, so the test needs no network.
func TestInitWritesARecipeThatWorksAnywhere(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := runInit(commandOptions{ConfigFile: path, Quiet: true}, nil); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	amends := `amends "` + schema.URI() + `"`
	if !strings.HasPrefix(string(written), amends+"\n") {
		t.Fatalf("starter file does not amend the published package:\n%s", written)
	}
	local, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	recipe := strings.Replace(string(written), amends, `amends "`+local+`"`, 1)
	if err := os.WriteFile(path, []byte(recipe), 0600); err != nil {
		t.Fatal(err)
	}
	// A registry name, so that Podman does not have to guess one.
	if !strings.Contains(recipe, `"docker.io/library/`) {
		t.Fatalf("starter image is a short name:\n%s", recipe)
	}
	opts := commandOptions{ConfigFile: path}
	if err := runValidate(context.Background(), opts, nil); err != nil {
		t.Fatalf("validate refuses the starter file: %v", err)
	}
}
