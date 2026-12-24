package drafts

import (
	"slices"
	"strings"
	"testing"
)

// A draft is given a variable for the one written form, and for nothing that
// comes close to it.
func TestReads(t *testing.T) {
	for text, want := range map[string]string{
		`a = read("env:BRINE_VAR_ONE")`:                                         "BRINE_VAR_ONE",
		`a = read?("env:BRINE_VAR_ONE") ?? "x"`:                                 "BRINE_VAR_ONE",
		`a = "x\(read("env:BRINE_VAR_B"))y\(b(read?("env:BRINE_VAR_A")))"`:      "BRINE_VAR_A BRINE_VAR_B",
		`a = read ("env:BRINE_VAR_ONE")`:                                        "",
		`a = read("env:HOME")`:                                                  "",
		`a = read("env:BRINE_VAR_ONE" + b)`:                                     "",
		`a = read("env:BRINE_VAR_\(b)")`:                                        "",
		`a = read*("env:BRINE_VAR_ONE")`:                                        "",
		`a = bread("env:BRINE_VAR_ONE")`:                                        "",
		`a = read?;("env:BRINE_VAR_" + "ONE")`:                                  "",
		"a = 1 // x\rb = read(\"env:BRINE_VAR_ONE\")\fc = read(\"env:BRINE_VAR": "BRINE_VAR_ONE",
	} {
		if got := strings.Join(Reads(map[string]string{"compose.pkl": text}), " "); got != want {
			t.Errorf("%q: %q, not %q", text, got, want)
		}
	}
}

// Everything that has the words is marked, whatever it is dressed as, but for the
// forms that say all of what they do.
func TestMarks(t *testing.T) {
	files := map[string]string{"schema.pkl": "x = 1\n", "conf/app.conf": "listen 80\n"}
	for text, want := range map[string]string{
		// What the first two scanners missed.
		`a = read?;("env:BRINE_VAR_" + "UNREAD")`:             MarkReads,
		"#!/x \"\"\"\na = read(b)\n// \"\"\"":                 MarkScript + " " + MarkReads,
		"\ufeff#!/x":                                          MarkScript,
		"a = read\f(b)":                                       MarkReads,
		"// x\ra = read(b)":                                   MarkReads,
		`a = read("schema.pkl").uri`:                          MarkReads + " " + MarkPlace,
		`a = read("schema.pkl").text; b = c.uri`:              MarkFile + " " + MarkPlace,
		"a = c.\n  uri":                                       MarkPlace,
		`a = "\(read("schema.pkl"))"`:                         MarkReads,
		`a = read("schema.pkl")`:                              MarkReads,
		`a = read("schema.pkl").toMap()`:                      MarkReads,
		`import "pkl:%72eflect" as r`:                         MarkImports,
		`import "pkl:\u{72}eflect" as r`:                      MarkImports,
		`module a extends "pkl:%72eflect"`:                    MarkImports,
		`amends "pkl:Project"`:                                MarkPlace,
		`a = p.projectFileUri`:                                MarkPlace,
		`a = import("pkl:reflect")`:                           MarkImports + " " + MarkPlace,
		`import "pkl:reflect#x" as r`:                         MarkPlace,
		`a = import("schema.pkl")`:                            MarkImports,
		`import* "*.pkl" as all`:                              MarkImports,
		`import /* x */ "schema.pkl"`:                         MarkImports,
		`a = read*("conf/*")`:                                 MarkReads,
		`a = read("env:HOME")`:                                MarkReads,
		`a = read("env:BRINE_VAR_ONE" )`:                      MarkReads,
		"a = read(\n\"env:BRINE_VAR_ONE\")":                   MarkReads,
		`a = read("env:BRINE_VAR_ONE") + read(b)`:             MarkReads,
		`a = read("file:///etc/passwd").text`:                 MarkReads,
		`a = read("gone.txt").text`:                           MarkReads,
		`a = read("%73chema.pkl").text`:                       MarkReads,
		"a = `read`(b)":                                       MarkReads,
		`// read the manual`:                                  MarkReads,
		`a = "read me"`:                                       MarkReads,
		`a = read("schema.pkl").text`:                         MarkFile,
		`a = read?("./conf/app.conf")?.text`:                  MarkFile,
		`a = read("env:BRINE_VAR_ONE") ?? "x"`:                "",
		`a = read?("env:BRINE_VAR_ONE")`:                      "",
		`import "schema.pkl" as s`:                            "",
		`import "pkl:math"`:                                   "",
		`amends "package://example.test/a@1.0.0#/dill.pkl"`:   "",
		`class A extends B { bread = 1; reader = 2; ready=3}`: "",
		`// these import the others`:                          "",
	} {
		for _, name := range []string{"compose.pkl", "x.txt"} {
			files[name] = text
			var got []string
			for _, m := range Marks(files, []string{name}) {
				got = append(got, m.Kind)
			}
			delete(files, name)
			slices.Sort(got)
			wanted := strings.Fields(want)
			slices.Sort(wanted)
			if !slices.Equal(got, wanted) {
				t.Errorf("%s: %q: %q, not %q", name, text, got, wanted)
			}
		}
	}
	got := Marks(map[string]string{"b.pkl": "x = 1\n  y = read(z) + read(w)\n", "conf/a.pkl": "a = read(\"../b.pkl\").text", "c.pkl": "read(it)"}, []string{"conf/a.pkl", "b.pkl"})
	if !slices.Equal(got, []Mark{{MarkReads, "b.pkl", 2, "y = read(z) + read(w)"}, {MarkFile, "conf/a.pkl", 1, "b.pkl"}}) {
		t.Fatal(got)
	}
	// A long line is cut around the word, not before it.
	long := Marks(map[string]string{"a.pkl": strings.Repeat("é", 500) + " read(it) " + strings.Repeat("é", 500)}, []string{"a.pkl"})
	if len(long) != 1 || !strings.Contains(long[0].Text, "read(it)") || len(long[0].Text) > maxMarkText+10 {
		t.Fatal(long)
	}
}

func FuzzMarks(f *testing.F) {
	f.Add("a = \"\\(read(\"env:A\"))\" /* `\n#!")
	f.Fuzz(func(t *testing.T, text string) {
		files := map[string]string{"a.pkl": text}
		Reads(files)
		// Without the four forms, no word goes unmarked.
		if strings.Contains(text, "read(b)") && !slices.ContainsFunc(Marks(files, []string{"a.pkl"}), func(m Mark) bool { return m.Kind == MarkReads }) && readWord.MatchString(text) {
			t.Errorf("%q", text)
		}
	})
}
