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
