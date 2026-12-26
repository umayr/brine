package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// The policy of a page runs neither what an attribute holds nor a script that
// arrives later, so no template may count on either.
func TestTemplatesRunNothingThePolicyStops(t *testing.T) {
	t.Parallel()
	attribute := regexp.MustCompile(`\son[a-z]+=|hx-on|hx-trigger="[^"]*\[|hx-(?:vals|vars|headers)=["']js:|javascript:`)
	err := fs.WalkDir(templateFS, "templates", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		src, err := fs.ReadFile(templateFS, path)
		if found := attribute.FindString(string(src)); found != "" {
			t.Errorf("%s has %q", path, found)
		}
		if strings.HasPrefix(path, "templates/partials/") && strings.Contains(string(src), "<script") {
			t.Errorf("%s has a script", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
