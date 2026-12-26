package pkl

import (
	"maps"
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
		`dill.variable /* x */ ("A")`:   {nil, false},
		`read /* x */ ("env:HOME")`:     {nil, false},
		`read?;("env:HOME")`:            {nil, false},
		"dill.`optional`(\"A\")":        {nil, false},
		`// read this: it is optional`:  {nil, true},
	} {
		if names, only := Variables(src); !slices.Equal(names, want.names) || only != want.only {
			t.Errorf("%s: %v %v, want %v %v", src, names, only, want.names, want.only)
		}
	}
}

func TestOtherUses(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]int{
		`dill.variable("A", 1) dill.required("B") dill.optional("C" )`: 0,
		`variables = 1; typealias VariableName = String`:               0,
		`dill.variable(name, 1)`:                                       1,
		`dill . variable ("a")`:                                        1,
		"dill.`optional`(\"A\")":                                       1,
		`dill.required(#"A"#) // optional`:                             2,
	} {
		if got := OtherUses(src); len(got) != want {
			t.Errorf("%s: %v, want %d", src, got, want)
		}
	}
}

func TestDefaults(t *testing.T) {
	t.Parallel()
	got := Defaults(`dill.variable("PORT", 8080) dill.variable("TZ", "UTC") dill.variable("ON", true)
		dill.variable("SSH", "22") dill.variable("SSH", 22) dill.variable("EMPTY", "")
		dill.variable("TWO", 1) dill.variable("TWO", 2) dill.variable("MADE", "a" + "b")
		dill.variable("ESCAPED", "a\(b)") dill.variable("NAMED", other) dill.required("MUST")`)
	want := map[string]string{"PORT": "8080", "TZ": "UTC", "ON": "true", "SSH": "22", "EMPTY": ""}
	if !maps.Equal(got, want) {
		t.Fatal(got)
	}
}
