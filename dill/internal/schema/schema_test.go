package schema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersion(t *testing.T) {
	t.Cleanup(func() { UseRelease("Dill", "") })
	for build, want := range map[string]string{
		"v0.43.0":              "0.43.0",
		"v1.2.30":              "1.2.30",
		"v0.43.0-3-g47563275":  "0.43.0",
		"v0.43.0-dirty":        "0.43.0",
		"v0.9.0-800-g47563275": Oldest,
		"47563275":             Oldest,
		"dev":                  Oldest,
		"":                     Oldest,
	} {
		UseRelease("Dill", build)
		if got := URI(); got != "package://pkg.ushd.ca/dill@"+want+"#/dill.pkl" {
			t.Errorf("%q: %s", build, got)
		}
	}
	// A build with no version cannot say what is newer.
	UseRelease("Dill", "")
	if why := unreadable("99.0.0"); why != "" {
		t.Error(why)
	}
}

// Pkl is given a cache with nothing but the schema in it, which is then removed.
func TestEvaluateGivesTheSchemaAlone(t *testing.T) {
	recipe := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(recipe, []byte("package://pkg.ushd.ca/dill@0.33.0#/dill.pkl"), 0o600); err != nil {
		t.Fatal(err)
	}
	var used string
	_, err := Evaluate(recipe, func(cache, _ string) (string, error) {
		used = cache
		if files, _ := filepath.Glob(filepath.Join(cache, "*", "*", "*", "*")); len(files) != 2 || filepath.Dir(files[0]) != filepath.Join(cache, layout, host, "dill@0.33.0") {
			t.Error(files)
		}
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(used); !os.IsNotExist(err) {
		t.Error("the cache is still there:", err)
	}
}

// A Pkl that keeps packages somewhere else would not find the schema.
func TestEvaluateRefusesAnotherCacheLayout(t *testing.T) {
	_, err := Evaluate("none.pkl", func(cache, _ string) (string, error) {
		return "", os.MkdirAll(filepath.Join(cache, "package-3", host, "dill@0.33.0"), 0o755)
	})
	if err == nil || !strings.Contains(err.Error(), "use that version") {
		t.Fatal(err)
	}
}
