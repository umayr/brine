package pkl

import (
	"strings"
	"testing"
)

func TestBothNamesOfTheSchema(t *testing.T) {
	for _, line := range []string{`amends "dill:schema@0.43.0"`, `amends "dill:schema@0.43.0"`} {
		recipe := line + "\n\n\n"
		if !AmendsDill(recipe) {
			t.Errorf("not a stack: %s", line)
		}
		if got := AmendingNewest(recipe); got != `amends "`+SchemaURI+"\"\n\nconfig {}\n" {
			t.Errorf("%s: %s", line, got)
		}
	}
	if !AmendsDill("amends \"dill:schema\"\n\n\n") {
		t.Error("not a stack without a version")
	}
	if !strings.HasPrefix(SchemaURI, "dill:schema@") {
		t.Error(SchemaURI)
	}
	for _, line := range []string{`amends "dill:restic@0.35.0"`, `amends "pkl:Project"`, `import "dill:schema" as dill`, `amends "dill:schemas@0.35.0"`} {
		if AmendsDill(line + "\n") {
			t.Errorf("a stack: %s", line)
		}
	}
}
