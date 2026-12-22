//go:build linux || darwin

package hosthelper

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Scripts inherit the helper's umask: a restrictive one would have a restore
// script create files that the service cannot read.
func TestUnitLeavesScriptsTheUsualUmask(t *testing.T) {
	unit, err := os.ReadFile("../../packaging/brine-host-helper.service")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unit), "\nUMask=") {
		t.Error("the unit changes the umask of every script")
	}
}

// Names and services may both contain "-", so the documented ZFS example must
// not join them with it.
func TestZFSExampleNamesAreDistinct(t *testing.T) {
	doc, err := os.ReadFile("../../docs/host-helper.md")
	if err != nil {
		t.Fatal(err)
	}
	_, script, found := strings.Cut(string(doc), "## Example: ZFS\n\n```sh\n")
	script, _, closed := strings.Cut(script, "\n```")
	if !found || !closed {
		t.Fatal("no example")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "zfs"), []byte("#!/bin/sh\necho \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot := func(stack, service string) string {
		cmd := exec.Command("/bin/sh", "-c", script, "zfs-data.sh", "tank/apps/x")
		cmd.Env = []string{"PATH=" + bin, "BRINE_OPERATION=save", "BRINE_STACK=" + stack,
			"BRINE_SERVICE=" + service, "BRINE_SNAPSHOT_ID=snap-1"}
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.HasPrefix(string(out), "snapshot tank/apps/x@brine") {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	if a, b := snapshot("a-b", "c"), snapshot("a", "b-c"); a == b {
		t.Errorf("two services share %s", a)
	}
}

// The documented script destroys the one snapshot it is given, passes for done
// when that is gone, and fails when it cannot tell or is given no ID.
func TestZFSExampleRemovesOneSnapshot(t *testing.T) {
	doc, err := os.ReadFile("../../docs/host-helper.md")
	if err != nil {
		t.Fatal(err)
	}
	_, script, _ := strings.Cut(string(doc), "## Example: ZFS\n\n```sh\n")
	script, _, closed := strings.Cut(script, "\n```")
	if !closed {
		t.Fatal("no example")
	}
	const of = "tank/x@brine:s:db:"
	for name, tc := range map[string]struct {
		id, pool, destroyed string
		fails               bool
	}{
		"listed":           {id: "aa", pool: of + "aa\n" + of + "aab\n" + of + "\ntank/x@brine:s.x:db:aa", destroyed: of + "aa"},
		"already gone":     {id: "a", pool: of + "aa\n" + of + "aab"},
		"no snapshots":     {id: "aa"},
		"no ID":            {pool: of + "\n" + of + "aa", fails: true},
		"unreadable pool":  {id: "aa", pool: "unreadable", fails: true},
		"a pattern's name": {id: ".*", pool: of + "aa"},
	} {
		t.Run(name, func(t *testing.T) {
			bin := t.TempDir()
			fake := "#!/bin/sh\ncase $1 in\nlist) [ \"$POOL\" != unreadable ] || exit 1; printf '%s\\n' \"$POOL\" ;;\n*) echo \"$@\" >> \"$OUT\" ;;\nesac\n"
			if err := os.WriteFile(filepath.Join(bin, "zfs"), []byte(fake), 0o700); err != nil {
				t.Fatal(err)
			}
			out := filepath.Join(bin, "out")
			cmd := exec.Command("/bin/sh", "-c", script, "zfs-data.sh", "tank/x")
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "POOL=" + tc.pool, "OUT=" + out, "BRINE_OPERATION=remove",
				"BRINE_STACK=s", "BRINE_SERVICE=db", "BRINE_SNAPSHOT_ID=" + tc.id}
			text, err := cmd.CombinedOutput()
			if (err != nil) != tc.fails {
				t.Errorf("%v: %s", err, text)
			}
			want := ""
			if tc.destroyed != "" {
				want = "destroy " + tc.destroyed + "\n"
			}
			if got, _ := os.ReadFile(out); string(got) != want {
				t.Errorf("ran %q, want %q", got, want)
			}
		})
	}
}

// systemd's default stops the whole unit when the kernel kills a script for
// memory, which takes the socket away from every other run.
func TestUnitSurvivesAScriptRunningOutOfMemory(t *testing.T) {
	unit, err := os.ReadFile("../../packaging/brine-host-helper.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(unit), "\nOOMPolicy=continue\n") {
		t.Error("an out-of-memory script stops the helper")
	}
}
