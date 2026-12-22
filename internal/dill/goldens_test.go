package dill

import (
	"os"
	"strings"
	"testing"
)

const goldens = "testdata/dill-0.30.0"

func TestGoldensMatchBundledDill(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(dockerfile), "\nARG DILL_VERSION=")
	version, _, _ := strings.Cut(rest, "\n")
	if !found || goldens != "testdata/dill-"+version {
		t.Fatalf("goldens are %s but the Dockerfile bundles Dill %s; run make dill-goldens", goldens, version)
	}
}
