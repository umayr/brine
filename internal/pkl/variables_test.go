package pkl

import (
	"slices"
	"testing"
)

func TestVariables(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]struct {
		names []string
		only  bool
	}{
		`dill.variable("PORT", 8080) + dill.required("HOST") + d.optional("TAG")`: {[]string{"PORT", "HOST", "TAG"}, true},
		"dill.variable(\n  \"PORT\", 8080) dill.variable(\"PORT\", 1)":            {[]string{"PORT"}, true},
		`read("env:DILL_VAR_A") read?("env:DILL_VAR_B")`:                          {[]string{"A", "B"}, true},
		`name = "app"`: {nil, true},
		// Whatever else is read is not only variables.
		`dill.variable("PO" + "RT", 1)`: {nil, false},
		`dill.variable("A\(b)", 1)`:     {nil, false},
		`dill.required(name)`:           {nil, false},
		`read("env:HOME")`:              {nil, false},
		`read("env:DILL_VAR_" + "A")`:   {nil, false},
		`read("file:/etc/passwd")`:      {nil, false},
		`read*("env:DILL_VAR_*")`:       {nil, false},
		`dill.variable("A", read("b"))`: {[]string{"A"}, false},
	} {
		if names, only := Variables(src); !slices.Equal(names, want.names) || only != want.only {
			t.Errorf("%s: %v %v, want %v %v", src, names, only, want.names, want.only)
		}
	}
}
