package main

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
)

func TestARefusedDataFolderIsNamedWithWhatItNeeds(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, err := buildAuth(&config.Config{DataDir: dir}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "mode 0700") {
		t.Fatalf("the refusal does not help: %v", err)
	}
}
