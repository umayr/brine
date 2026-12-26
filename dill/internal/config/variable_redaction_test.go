package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dill:helpers reads a variable by a name that the recipe does not spell out, so
// the value of every variable that is set is left out of errors.
func TestVariableValuesAreNotShown(t *testing.T) {
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ value, imported, body, want string }{
		"read by the helper": {
			value: "planted-value",
			body:  `services { ["a"] { image = "x"; restart = dill.variable("X", "no") } }`,
			want:  "[redacted]",
		},
		"read by an imported file only": {
			value:    "planted-value",
			imported: `restart: String = dill.required("X")`,
			body:     `services { ["a"] { image = "x"; restart = other.restart } }`,
			want:     "[redacted]",
		},
		"refused by Dill and not by Pkl": {
			value: "planted-value",
			body:  `services { ["a"] { image = "x"; dependsOn { [dill.required("X")] {} } } }`,
			want:  "[redacted]",
		},
		"not a number": {
			value: "planted-value",
			body:  `services { ["a"] { image = "x"; ports { ["web"] { target = dill.variable("X", 80) } } } }`,
			want:  "The variable X must be a whole number.",
		},
		"a number that does not fit": {
			value: "70000",
			body:  `services { ["a"] { image = "x"; ports { ["web"] { target = dill.variable("X", 80) } } } }`,
			want:  `dill.variable("X", 80)`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("DILL_VAR_X", tc.value)
			dir := t.TempDir()
			const helpers = "import \"dill:helpers\" as dill\n"
			main := fmt.Sprintf("amends %q\n%s", filepath.ToSlash(schema), helpers)
			if tc.imported != "" {
				main += "import \"other.pkl\"\n"
				if err := os.WriteFile(filepath.Join(dir, "other.pkl"), []byte(helpers+tc.imported+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, "compose.pkl")
			if err := os.WriteFile(path, []byte(main+tc.body+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(context.Background(), path)
			if err == nil {
				t.Fatal("loaded")
			}
			said := err.Error()
			if e, ok := err.(*EvaluatorError); ok {
				for _, d := range e.Diagnostics {
					said += "\n" + d.Message
				}
			}
			if !strings.Contains(said, tc.want) || strings.Contains(said, tc.value) {
				t.Errorf("want %q and not the value:\n%s", tc.want, said)
			}
		})
	}
}
