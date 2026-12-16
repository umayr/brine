package remoteui

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestEveryRemotePathIsClassified(t *testing.T) {
	declared := append(slices.Clone(MutatingPaths), ReadOnlyPaths...)
	literal := regexp.MustCompile(`"(/remote(?:/[a-z][a-z-]*)*/?)["?]`)
	files, _ := filepath.Glob("*.go")
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") || name == "paths.go" {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
			if !slices.Contains(declared, m[1]) {
				t.Errorf("%s: path %q is not declared in MutatingPaths or ReadOnlyPaths (paths.go); classify it so auditing covers it", name, m[1])
			}
		}
	}
}
