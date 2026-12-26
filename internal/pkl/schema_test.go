package pkl

import (
	"strings"
	"testing"
)

func TestBothNamesOfTheSchema(t *testing.T) {
	for _, line := range []string{`amends "package://pkg.ushd.ca/dill@0.35.0#/dill.pkl"`, `amends "dill:schema@0.35.0"`} {
		recipe := line + "\n\nconfig {}\n"
		if !AmendsDill(recipe) {
			t.Errorf("not a stack: %s", line)
		}
		if got := AmendingNewest(recipe); got != `amends "`+SchemaURI+"\"\n\nconfig {}\n" {
			t.Errorf("%s: %s", line, got)
		}
	}
	if !AmendsDill("amends \"dill:schema\"\n\nconfig {}\n") {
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
