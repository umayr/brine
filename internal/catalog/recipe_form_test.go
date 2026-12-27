package catalog

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A recipe writes only fields: no shipped one names a class of Dill's schema.
func TestShippedRecipesNameNoClass(t *testing.T) {
	schema, err := os.ReadFile("../../dill/dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	var classes []string
	for _, m := range regexp.MustCompile(`(?m)^(?:abstract |open )?class (\w+)`).FindAllStringSubmatch(string(schema), -1) {
		classes = append(classes, m[1])
	}
	if len(classes) == 0 {
		t.Fatal("no classes found in the schema")
	}
	made := regexp.MustCompile(`\bnew\s+(?:\w+\.)?([A-Z]\w*)`)
	recipes := 0
	for _, folder := range []string{"../../dill/examples", "apps", "../recipes/files"} {
		err := filepath.WalkDir(folder, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || filepath.Ext(path) != ".pkl" {
				return err
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			recipes++
			for _, m := range made.FindAllStringSubmatch(string(text), -1) {
				// Examples make these to share them between services.
				shared := strings.HasPrefix(path, "../../dill/examples") && (m[1] == "Service" || m[1] == "HealthCheck")
				if slices.Contains(classes, m[1]) && !shared {
					t.Errorf("%s: %s", path, m[0])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if recipes < 20 {
		t.Fatalf("only %d recipes found", recipes)
	}
}
