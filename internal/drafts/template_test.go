package drafts

import (
	"slices"
	"testing"
)

// A variable that only a template of the stack reads is one the draft reads.
func TestReadsOfATemplate(t *testing.T) {
	got := Reads(map[string]string{
		"compose.pkl": "amends \"web.pkl\"\nname = \"blog\"\n",
		"web.pkl":     "open module web\nextends \"dill:schema\"\nimport \"dill:helpers\" as dill\nlocal port = dill.variable(\"PORT\", 8080)\n",
	})
	if !slices.Equal(got, []string{"DILL_VAR_PORT"}) {
		t.Fatal(got)
	}
}
