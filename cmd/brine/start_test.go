package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
)

// "--secure-cookies true --metrics" would run without --metrics.
func TestAStrayWordIsRefused(t *testing.T) {
	args, flags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = args, flags })
	flag.CommandLine = flag.NewFlagSet("brine", flag.ContinueOnError)
	os.Args = []string{"brine", "--data-dir", t.TempDir(), "--secure-cookies", "true", "--metrics"}
	if err := run(); err == nil || !strings.Contains(err.Error(), `unexpected argument "true"`) {
		t.Fatal(err)
	}
}

func TestTheImageNeedsADataFolder(t *testing.T) {
	const own = "1 0 0:1 / / rw - overlay overlay rw\n2 1 0:2 /etc/hosts /etc/hosts rw - ext4 /dev/sda1 rw\n"
	const mounted = own + "3 1 0:2 /srv/brine /data rw - ext4 /dev/sda1 rw\n"
	for _, tc := range []struct {
		name, mounts, dir, bind string
		refused, warned         bool
	}{
		{"its own defaults", own, "/data", "127.0.0.1", true, false},
		{"only a port", own, "/data", "0.0.0.0", true, false},
		{"a mount at the default", mounted, "/data", "0.0.0.0", false, false},
		{"a folder named by its user", own, "/var/lib/brine", "0.0.0.0", false, false},
		{"loopback in the container", mounted, "/data", "127.0.0.1", false, true},
	} {
		file := filepath.Join(t.TempDir(), "mountinfo")
		if err := os.WriteFile(file, []byte(tc.mounts), 0o600); err != nil {
			t.Fatal(err)
		}
		said := ""
		err := checkInImage(&config.Config{DataDir: tc.dir, Bind: tc.bind}, file, func(f string, a ...any) { said += fmt.Sprintf(f, a...) })
		if (err != nil) != tc.refused || strings.Contains(said, "0.0.0.0") != tc.warned {
			t.Errorf("%s: %v, said %q", tc.name, err, said)
		}
	}
}
