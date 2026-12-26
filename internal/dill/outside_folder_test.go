package dill

import (
	"strings"
	"testing"
)

func TestOutsideFolderNamesTheFolderAndTheImport(t *testing.T) {
	pkl := "–– Pkl Error ––\nRefusing to load module `file:///data/local-agent/projects/0123abcd/shared.pkl` because it is not within the root directory (`--root-dir`).\n\n1 | import \"../shared.pkl\"\n    ^^^^^^^^^^^^^^^^^^^^^^\nat compose#shared (file:///data/local-agent/projects/0123abcd/web/compose.pkl, line 1)\n"
	got, ok := OutsideFolder(pkl, "/data/stacks/web")
	if !ok {
		t.Fatal("not recognised")
	}
	want := `The recipe reads a file outside its stack's folder, /data/stacks/web, in: import "../shared.pkl". Move the file into that folder and import it from there; a stack from Git can also import the .pkl files of its repository`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if strings.Contains(got, "projects/0123abcd") {
		t.Fatal("the copied folder's path is shown")
	}
	read := "Refusing to read resource `file:///snap/x/secret.txt` because it is not within the root directory (`--root-dir`)."
	if got, ok := OutsideFolder(read, "/data/stacks/web"); !ok || strings.Contains(got, "/snap/") || !strings.HasPrefix(got, "The recipe reads a file outside its stack's folder, /data/stacks/web.") {
		t.Fatalf("resource: %q %v", got, ok)
	}
	if _, ok := OutsideFolder("Type mismatch: expected String", "/data/stacks/web"); ok {
		t.Fatal("another error was rewritten")
	}
}
