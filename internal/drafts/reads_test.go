package drafts

import (
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

// A draft is given a variable for the written forms, and for nothing that comes
// close to them.
func TestReads(t *testing.T) {
	for text, want := range map[string]string{
		`a = dill.variable("PORT", 8080)`:                                 "PORT",
		`a = dill.required("HOST") + (dill.optional("TAG") ?? "")`:        "HOST TAG",
		`a = read?("env:DILL_VAR_ONE") ?? "x"`:                            "ONE",
		`a = "x\(dill.required("B"))y\(b(dill.optional("A")))"`:           "A B",
		"a = dill.variable (\n\"ONE\" , 1)":                               "ONE",
		`a = dill.variable /* x */ ("ONE", 1)`:                            "",
		`a = dill.variable("one", 1)`:                                     "",
		`a = dill.variable(#"ONE"#, 1)`:                                   "",
		`a = dill.variable("""\nONE\n""", 1)`:                             "",
		`a = dill.variable("ONE" + b, 1)`:                                 "",
		`a = dill.variable("ONE\(b)", 1)`:                                 "",
		`a = dill.variable("O\u{4e}E", 1)`:                                "",
		`a = dill.variable(b, 1)`:                                         "",
		"a = dill.`variable`(\"ONE\", 1)":                                 "",
		`a = myvariable("ONE") + dill.variables("TWO")`:                   "",
		`a = read("env:HOME") + read("env:DILL_VAR_" + "ONE")`:            "",
		`a = read("env:DILL_VAR_\(b)") + read*("env:DILL_VAR_ONE")`:       "",
		"a = 1 // x\rb = dill.required(\"ONE\")\fc = dill.required(\"TWO": "ONE",
	} {
		var got []string
		for _, name := range Reads(map[string]string{"compose.pkl": text}) {
			got = append(got, strings.TrimPrefix(name, "DILL_VAR_"))
		}
		if got := strings.Join(got, " "); got != want {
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
		`a = read?;("env:DILL_VAR_" + "UNREAD")`:              MarkReads,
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
		`a = read("env:DILL_VAR_ONE") + read(b)`:              MarkReads,
		`a = read("env:BRINE_VAR_ONE")`:                       MarkReads,
		`a = read("file:///etc/passwd").text`:                 MarkReads,
		`a = read("gone.txt").text`:                           MarkReads,
		`a = read("%73chema.pkl").text`:                       MarkReads,
		"a = `read`(b)":                                       MarkReads,
		`// read the manual`:                                  MarkReads,
		`a = "read me"`:                                       MarkReads,
		`a = read("schema.pkl").text`:                         MarkFile,
		`a = read?("./conf/app.conf")?.text`:                  MarkFile,
		`a = read("env:DILL_VAR_ONE" ) ?? "x"`:                "",
		"a = read?(\n\"env:DILL_VAR_ONE\")":                   "",
		`import "schema.pkl" as s`:                            "",
		`import "pkl:math"`:                                   "",
		`amends "package://example.test/a@1.0.0#/dill.pkl"`:   "",
		`class A extends B { bread = 1; reader = 2; ready=3}`: "",
		`// these import the others`:                          "",

		// The helpers, called for one variable that is named.
		`import "dill:helpers" as dill`:                         "",
		`p = dill.variable("PORT", 8080)`:                       "",
		"p = dill.required(\n  \"A\") + dill?.optional(\"B\" )": "",
		`x { variables = 1; VariableName = 2; dillweed = 3 }`:   "",
		`amends "dill:schema@0.45.0"`:                           "",
		`image = "ghcr.io/example/dill:1"`:                      "",
		`a = dill.restic`:                                       "",
		`import "lib/dill.pkl" as other`:                        "",
		// Any other use of the words.
		`p = dill.variable(name, 1)`:               MarkReads,
		`p = dill.variable("PO" + "RT", 1)`:        MarkReads,
		`p = dill.variable("A\(b)", 1)`:            MarkReads,
		`p = dill.variable("\u{41}", 1)`:           MarkReads,
		`p = dill.variable(#"A"#, 1)`:              MarkReads,
		`p = dill.required("lower")`:               MarkReads,
		`p = dill.optional /* "A") */ (b)`:         MarkReads,
		"p = dill.required // \"A\")\n(b)":         MarkReads,
		"p = dill.`variable`(\"A\", 1)":            MarkReads,
		`p = dill.variable`:                        MarkReads,
		`a = "optional"`:                           MarkReads,
		`// required`:                              MarkReads,
		`p = dill.variable("A", dill.required(b))`: MarkReads,
		// Anything else under the name dill.
		`import "evil.pkl" as dill`:                           MarkName,
		`import "dill:rclone.pkl" as dill`:                    MarkName,
		`import "dill:helpers2" as dill`:                      MarkName,
		`import "lib/dill.pkl"`:                               MarkName,
		`import "dill.pkl"`:                                   MarkName,
		`import "dill"`:                                       MarkName,
		`import "package://example.test/a@1.0.0#/dill.pkl"`:   MarkName,
		`import "lib/dill.pkl" // as x`:                       MarkName,
		"import \"evil.pkl\" as `dill`":                       MarkName,
		`import "evil.pkl" as /* x */ dill`:                   MarkName,
		`import /* x */ "lib/dill.pkl"`:                       MarkImports,
		`local dill = evil`:                                   MarkName,
		`local dill: Evil = x`:                                MarkName,
		`local/*x*/dill: Evil = x`:                            MarkName,
		`dill = evil`:                                         MarkName,
		`dill { variables = 1 }`:                              MarkName,
		`a = let (dill = evil) dill.restic`:                   MarkName,
		`a = (dill) -> dill.restic`:                           MarkName,
		`a = new Listing { for (dill in x) { dill.restic } }`: MarkName,
		`a = new Dynamic { dill -> dill.restic }`:             MarkName,
		`function f(dill: Evil) = dill.restic`:                MarkName,
		`import "%64ill.pkl"`:                                 MarkImports,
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

// A recipe may be one very long line, which takes a time in step with its
// length.
func TestMarksOfALongLine(t *testing.T) {
	// Each word takes well under a second, and some seconds with the race
	// detector.
	bound := 2 * time.Second
	if info, ok := debug.ReadBuildInfo(); ok && slices.Contains(info.Settings, debug.BuildSetting{Key: "-race", Value: "true"}) {
		bound = 40 * time.Second
	}
	for word, kind := range map[string]string{"read ": MarkReads, "dill ": MarkName, "variable ": MarkReads} {
		marks := func(size int) []Mark {
			return Marks(map[string]string{"a.pkl": strings.Repeat(word, size/len(word))}, []string{"a.pkl"})
		}
		// The line repeats itself, so a short one has every mark of a long one.
		want := marks(1 << 10)
		start := time.Now()
		got := marks(512 << 10)
		took := time.Since(start)
		if !slices.Equal(got, want) {
			t.Errorf("%q: %v, not %v", word, got, want)
		}
		head := Mark{kind, "a.pkl", 1, strings.Repeat(word, maxMarkText)[:maxMarkText] + "…"}
		if !slices.Contains(got, head) {
			t.Errorf("%q: no %v in %v", word, head, got)
		}
		t.Logf("%q took %v, bound %v", word, took, bound)
		if took > bound {
			t.Errorf("%q took %v", word, took)
		}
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
