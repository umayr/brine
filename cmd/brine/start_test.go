package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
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
		testutil.Write(t, file, tc.mounts)
		said := ""
		err := checkInImage(&config.Config{DataDir: tc.dir, Bind: tc.bind}, file, func(f string, a ...any) { said += fmt.Sprintf(f, a...) })
		if (err != nil) != tc.refused || strings.Contains(said, "0.0.0.0") != tc.warned {
			t.Errorf("%s: %v, said %q", tc.name, err, said)
		}
	}
}

func TestAnUnusableNetworkRangeStopsTheStart(t *testing.T) {
	args, flags, set := os.Args, flag.CommandLine, networkRange
	t.Cleanup(func() { os.Args, flag.CommandLine, networkRange = args, flags, set })
	for _, value := range []string{"8.8.0.0/16", "10.0.0.0/30", ""} {
		flag.CommandLine = flag.NewFlagSet("brine", flag.ContinueOnError)
		os.Args = []string{"brine", "--network-range", value}
		if _, _, err := parseFlags(); err == nil || !strings.HasPrefix(err.Error(), "--network-range: ") {
			t.Errorf("brine, %q: %v", value, err)
		}
		if err := runAgent([]string{"--network-range", value}); err == nil || !strings.HasPrefix(err.Error(), "--network-range: ") {
			t.Errorf("brine agent, %q: %v", value, err)
		}
	}
}

// The help is also what a mistyped flag prints, into the container's log.
func TestTheHelpShowsNoSecretOfTheEnvironment(t *testing.T) {
	t.Setenv("BRINE_AUTH_PASSWORD", "synthetic-password")
	t.Setenv("BRINE_API_TOKEN", "synthetic-token")
	args, flags := os.Args, flag.CommandLine
	t.Cleanup(func() { os.Args, flag.CommandLine = args, flags })
	parse := func(arg ...string) (*config.Config, string) {
		var said strings.Builder
		flag.CommandLine = flag.NewFlagSet("brine", flag.ContinueOnError)
		flag.CommandLine.SetOutput(&said)
		os.Args = append([]string{"brine"}, arg...)
		cfg, _, err := parseFlags()
		testutil.OK(t, err)
		return cfg, said.String()
	}
	for _, arg := range []string{"--help", "--auth-pasword"} {
		if _, said := parse(arg); !strings.Contains(said, "-auth-password") || strings.Contains(said, "synthetic") {
			t.Errorf("%s: %s", arg, said)
		}
	}
	if cfg, _ := parse(); cfg.AuthPassword != "synthetic-password" || cfg.APIToken != "synthetic-token" {
		t.Error("the environment was not used")
	}
	if cfg, _ := parse("--auth-password=typed", "--api-token="); cfg.AuthPassword != "typed" || cfg.APIToken != "" {
		t.Error("a flag did not win over the environment")
	}
}
