package schema

import (
	"errors"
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

// Another package comes from the shared cache, and one that Pkl downloads goes
// there; the schema does neither.
func TestEvaluateSharesOtherPackages(t *testing.T) {
	shared, recipe := t.TempDir(), filepath.Join(t.TempDir(), "compose.pkl")
	at := func(cache string, parts ...string) string {
		return filepath.Join(append([]string{cache, layout}, parts...)...)
	}
	for _, path := range []string{at(shared, "example.com", "had@1.0.0"), at(shared, host, "other@1.0.0"), at(shared, host, "dill@0.33.0", "extracted")} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(recipe, []byte("package://pkg.ushd.ca/dill@0.33.0#/dill.pkl"), 0o600); err != nil {
		t.Fatal(err)
	}
	var used string
	_, err := Evaluate(shared, recipe, func(cache, _ string) (string, error) {
		used = cache
		for _, path := range []string{at(cache, "example.com", "had@1.0.0"), at(cache, host, "other@1.0.0")} {
			if _, err := os.Stat(path); err != nil {
				t.Error(err)
			}
		}
		if entries, _ := os.ReadDir(at(cache, host, "dill@0.33.0")); len(entries) != 2 {
			t.Error(entries)
		}
		return "", errors.Join(os.MkdirAll(at(cache, "example.org", "new@1.0.0"), 0o755), os.Mkdir(at(cache, host, "new@1.0.0"), 0o755))
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{at(shared, "example.org", "new@1.0.0"), at(shared, host, "new@1.0.0"), at(shared, "example.com", "had@1.0.0")} {
		if _, err := os.Stat(path); err != nil {
			t.Error(err)
		}
	}
	if _, err := os.Stat(used); !os.IsNotExist(err) {
		t.Error("the evaluation's own cache is still there:", err)
	}
	if entries, _ := os.ReadDir(at(shared, host, "dill@0.33.0")); len(entries) != 1 {
		t.Error("the shared copy of the schema was touched:", entries)
	}
}

// A Pkl that keeps packages somewhere else would download the schema.
func TestEvaluateRefusesAnotherCacheLayout(t *testing.T) {
	_, err := Evaluate(t.TempDir(), "none.pkl", func(cache, _ string) (string, error) {
		return "", os.MkdirAll(filepath.Join(cache, "package-3", host, "dill@0.33.0"), 0o755)
	})
	if err == nil || !strings.Contains(err.Error(), "use that version") {
		t.Fatal(err)
	}
}
