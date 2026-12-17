package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The .stderr fixtures are real reports from the pinned Pkl 0.31.1, with the
// temporary root replaced by @ROOT@. package-frame.stderr is constraint.stderr
// with the dill.pkl frame rewritten to the package URI Pkl prints for it.
func TestParsePklDiagnosticsGolden(t *testing.T) {
	names, err := filepath.Glob("../../testdata/pkl-diagnostics/*.stderr")
	if err != nil || len(names) < 8 {
		t.Fatalf("fixtures: %v %v", names, err)
	}
	for _, name := range names {
		base := strings.TrimSuffix(filepath.Base(name), ".stderr")
		t.Run(base, func(t *testing.T) {
			raw, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			proj := filepath.Join(root, "proj")
			if err := os.Mkdir(proj, 0o755); err != nil {
				t.Fatal(err)
			}
			text := strings.ReplaceAll(string(raw), "@ROOT@", root)
			got := ParsePklDiagnostics([]byte("pkl eval failed:\n"+text), proj)
			enc, err := json.MarshalIndent(got, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden := strings.TrimSuffix(name, ".stderr") + ".golden.json"
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(golden, append(enc, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatal(err)
			}
			if string(want) != string(enc)+"\n" {
				t.Fatalf("diagnostics differ\n got: %s\nwant: %s", enc, want)
			}
			for _, d := range got {
				if filepath.IsAbs(d.File) || strings.Contains(d.File, "..") || strings.Contains(d.Message, root) || strings.Contains(d.Message, "file:") || strings.Contains(d.Message, "package:") || strings.Contains(d.Message, "\n") {
					t.Fatalf("unsafe diagnostic %+v", d)
				}
			}
		})
	}
}

func TestParsePklDiagnosticsBounds(t *testing.T) {
	root := t.TempDir()
	var b strings.Builder
	b.WriteString("–– Pkl Error ––\n" + strings.Repeat("é", 400) + "\n\n")
	for i := 1; i <= 50; i++ {
		b.WriteString("at m#x (file://" + root + "/m.pkl, line " + string(rune('0'+i/10)) + string(rune('0'+i%10)) + ")\n\n")
	}
	got := ParsePklDiagnostics([]byte(b.String()), root)
	if len(got) != maxDiagnostics {
		t.Fatalf("got %d entries, want %d", len(got), maxDiagnostics)
	}
	if len(got[0].Message) > maxDiagnosticMessage || !strings.HasPrefix(got[0].Message, "é") {
		t.Fatalf("message %d bytes", len(got[0].Message))
	}
	if got := ParsePklDiagnostics([]byte("–– Pkl Error ––\nx\n\nat m (file://"+root+"/m.pkl, line 0)\n"), root); got != nil {
		t.Fatalf("line 0 accepted: %+v", got)
	}
}
