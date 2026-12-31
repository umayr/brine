package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What answers a request reads deploy records only as the request may see them.
func TestRecordsAreReadOnlyAsTheRequestMaySeeThem(t *testing.T) {
	t.Parallel()
	raw := regexp.MustCompile(`Deploys\.Records\(|[Rr]equests\.Store\.(Load|List|ListSince|UnresolvedSince)\(`)
	for _, pattern := range []string{"*.go", "../api/*.go"} {
		files, err := filepath.Glob(pattern)
		if err != nil || len(files) == 0 {
			t.Fatal(pattern, len(files), err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if at := raw.Find(data); at != nil {
				t.Errorf("%s reads records as they are (%s...): use deploys' Seen methods", file, at)
			}
		}
	}
}
