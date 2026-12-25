package main

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
)

func TestARefusedDataFolderIsNamedWithWhatItNeeds(t *testing.T) {
	dir := t.TempDir()
	testutil.OK(t, os.Chmod(dir, 0o755))
	_, err := buildAuth(&config.Config{DataDir: dir}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), dir) || !strings.Contains(err.Error(), "mode 0700") {
		t.Fatalf("the refusal does not help: %v", err)
	}
}
