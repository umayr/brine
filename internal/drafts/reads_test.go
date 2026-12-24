package drafts

import (
	"slices"
	"strings"
	"testing"
)

func TestReads(t *testing.T) {
	for text, want := range map[string]string{
		`a = read("env:ONE")`:                              "ONE",
		`a = read?("env:ONE") ?? "x"`:                      "ONE",
		"a = read (\n  \"env:ONE\"\n)":                     "ONE",
		`a = "x\(read("env:ONE"))y\(b(read?("env:TWO")))"`: "ONE TWO",
		`a = #"\#(read("env:ONE")) \(read("env:NO"))"#`:    "ONE",
		`a = read(#"env:ONE"#)`:                            "ONE",
		"a = \"\"\"\n  \" \\(read(\"env:ONE\"))\n  \"\"\"": "ONE",
		`// read("env:NO")` + "\n" + `a = read("env:ONE")`: "ONE",
		`/* read("env:NO") */ a = read("env:ONE")`:         "ONE",
		`a = "read(\"env:NO\")"`:                           "",
		`a = read("env:" + b)`:                             "",
		`a = read("env:\(b)")`:                             "",
		`a = read("env:\u{4f}NE")`:                         "",
		`a = read*("env:**")`:                              "",
		`a = bread("env:NO")`:                              "",
		"a = `read`(\"env:NO\")":                           "",
		`a = read("file:env:NO")`:                          "",
		`a = read("env:`:                                   "",
		`a = "\(`:                                          "",
		`a = read("env:ONE"`:                               "",
		`a = 1) b = read("env:ONE")`:                       "ONE",
	} {
		if got := strings.Join(Reads(map[string]string{"compose.pkl": text}), " "); got != want {
			t.Errorf("%s: %q, not %q", text, got, want)
		}
	}
	got := Reads(map[string]string{"a.pkl": `x = read("env:B")`, "b.pkl": `x = read("env:A")`, "notes.txt": `read("env:NO")`})
	if !slices.Equal(got, []string{"A", "B"}) {
		t.Fatal(got)
	}
}

func FuzzReads(f *testing.F) {
	f.Add(`a = "\(read("env:A"))" /* ` + "`")
	f.Fuzz(func(t *testing.T, text string) { Reads(map[string]string{"a.pkl": text}) })
}

// Unclears finds what keeps a reviewer from knowing what is read, however it is
// written, and nothing else.
func TestUnclears(t *testing.T) {
	for text, want := range map[string]string{
		`a = read("env:ONE")`:                               "",
		`a = read?("conf/x.txt")?.text`:                     "",
		`a = read*("conf/*.txt")`:                           "",
		`a = read(b)`:                                       WorkedOut,
		`a = read("env:" + b)`:                              WorkedOut,
		`a = read?("x\(b)")`:                                WorkedOut,
		`a = read*("x\(b)")`:                                WorkedOut,
		`a = read /* x */ (("env:ONE"))`:                    WorkedOut,
		`a = read("env:\u{4f}NE")`:                          WorkedOut,
		`a = read("env:%4fNE")`:                             WorkedOut,
		`a = read("""` + "\n  env:ONE\n  " + `""")`:         WorkedOut,
		"a = read(`b`)":                                     WorkedOut,
		`a = read*("env:**")`:                               WorkedOut,
		`a = "\(read(b))"`:                                  WorkedOut,
		`a = "read(b)" // read(b)`:                          "",
		"a = `read`(b)":                                     "",
		`import "pkl:reflect"`:                              Reflects,
		`import "pkl:reflect#x" as r`:                       Reflects,
		`import "pkl:math"`:                                 "",
		`a = import("pkl:reflect")`:                         Reflects,
		`module a extends "pkl:reflect"`:                    Reflects,
		`import "pkl:\u{72}eflect" as r`:                    WorkedOut,
		`import "pkl:%72eflect" as r`:                       WorkedOut,
		`amends "package://example.test/a@1.0.0#/dill.pkl"`: "",
		`class A extends B { c = "pkl:reflect" }`:           "",
	} {
		var got []string
		for _, u := range Unclears(map[string]string{"compose.pkl": text}) {
			got = append(got, u.Kind)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, not %q", text, got, want)
		}
	}
	got := Unclears(map[string]string{"b.pkl": "x = 1\ny = read(z) + 1\n", "notes.txt": "read(it)"})
	if len(got) != 1 || got[0] != (Unclear{WorkedOut, "b.pkl", "read(z) + 1"}) {
		t.Fatal(got)
	}
	// Pkl under another name.
	if got := Unclears(map[string]string{"b.pkl": `import "notes.txt" as n`, "notes.txt": "x = read(it)"}); len(got) != 1 || got[0].File != "notes.txt" {
		t.Fatal(got)
	}
}
