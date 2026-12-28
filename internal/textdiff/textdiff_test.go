package textdiff

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// patch is what reads the format, so it says whether a diff is right.
func TestUnifiedIsReadByPatch(t *testing.T) {
	patch, err := exec.LookPath("patch")
	if err != nil {
		t.Skip("no patch program")
	}
	var long []string
	for i := range 40 {
		long = append(long, "line "+strconv.Itoa(i))
	}
	text := strings.Join(long, "\n") + "\n"
	for name, c := range map[string][2]string{
		"two hunks":         {text, strings.NewReplacer("line 2\n", "two\n", "line 30\n", "").Replace(text)},
		"a new file":        {"", "a\nb\n"},
		"all gone":          {"a\nb\n", ""},
		"no newline":        {"a\nb", "a\nb\n"},
		"added at the end":  {text, text + "more"},
		"added at the top":  {text, "more\n" + text},
		"changes close by":  {text, strings.NewReplacer("line 10\n", "x\n", "line 17\n", "y\n").Replace(text)},
		"changes far apart": {text, strings.NewReplacer("line 10\n", "x\n", "line 18\n", "y\n").Replace(text)},
	} {
		diff, cut := Unified(c[0], c[1], 1<<20)
		if cut || diff == "" {
			t.Fatal(name, cut, diff)
		}
		file := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(file, []byte(c[0]), 0o600); err != nil {
			t.Fatal(err)
		}
		run := exec.Command(patch, "-s", file)
		run.Stdin = strings.NewReader("--- f\n+++ f\n" + diff)
		if out, err := run.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s\n%s", name, err, out, diff)
		}
		got, err := os.ReadFile(file)
		if err != nil && !os.IsNotExist(err) || string(got) != c[1] {
			t.Errorf("%s: %q, want %q\n%s", name, got, c[1], diff)
		}
	}
}

func TestUnifiedIsCutAtALine(t *testing.T) {
	diff, cut := Unified("", strings.Repeat("0123456789\n", 100), 64)
	if !cut || len(diff) > 64 || !strings.HasSuffix(diff, "+0123456789\n") {
		t.Fatalf("%v %q", cut, diff)
	}
}
