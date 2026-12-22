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
