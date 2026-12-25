package host_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// The order is DILL_PKL_PATH, beside the program, then PATH, and what is found
// has to run.
func TestFindPkl(t *testing.T) {
	stub := func(dir, script string) string {
		path := filepath.Join(dir, "pkl")
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	says := func(version string) string { return "#!/bin/sh\necho " + version + "\n" }
	onPath := stub(t.TempDir(), says("on-path"))
	named := stub(t.TempDir(), says("named"))
	t.Setenv("PATH", filepath.Dir(onPath))
	check := func(wantPath, wantVersion string) {
		t.Helper()
		path, version, err := host.FindPkl(t.Context(), "")
		if err != nil || path != wantPath || version != wantVersion {
			t.Fatalf("%q %q %v, want %q %q", path, version, err, wantPath, wantVersion)
		}
	}
	t.Setenv("DILL_PKL_PATH", "")
	check(onPath, "on-path")

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		t.Fatal(err)
	}
	beside := stub(filepath.Dir(self), says("beside"))
	defer os.Remove(beside)
	check(beside, "beside")

	t.Setenv("DILL_PKL_PATH", named)
	check(named, "named")

	broken := stub(t.TempDir(), "#!/no/such/loader\n")
	t.Setenv("DILL_PKL_PATH", broken)
	if _, _, err := host.FindPkl(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "needs glibc") {
		t.Fatal(err)
	}
	t.Setenv("DILL_PKL_PATH", "")
	t.Setenv("PATH", t.TempDir())
	_ = os.Remove(beside)
	if _, _, err := host.FindPkl(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "there is no pkl program") {
		t.Fatal(err)
	}
}
