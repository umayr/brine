package pkl

import (
	"os"
	"regexp"
	"testing"
)

func TestSchemaURIIsTheBundledDill(t *testing.T) {
	version := regexp.MustCompile(`dill@([0-9.]+)#`).FindStringSubmatch(SchemaURI)[1]
	for file, want := range map[string]string{
		"../../go.mod":     `(?m)github\.com/umayr/dill v` + regexp.QuoteMeta(version) + `$`,
		"../../Dockerfile": `(?m)^ARG DILL_VERSION=` + regexp.QuoteMeta(version) + `$`,
	} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(want).Match(content) {
			t.Errorf("%s does not bundle Dill %s, which SchemaURI names", file, version)
		}
	}
}
