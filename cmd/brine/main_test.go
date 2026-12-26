package main

import (
	"bytes"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/testutil"
)

// Retired options must stop startup rather than be accepted and ignored.
func TestRetiredOptionsAreUnknownFlags(t *testing.T) {
	for _, name := range []string{"profile", "secret-target", "secret-policy", "secret-pkl", "operation-state-dir", "coordination-state-dir", "coordination-layout", "coordination-daemon-id"} {
		t.Run(name, func(t *testing.T) {
			oldFlags, oldArgs := flag.CommandLine, os.Args
			t.Cleanup(func() { flag.CommandLine, os.Args = oldFlags, oldArgs })
			flag.CommandLine = flag.NewFlagSet("brine", flag.ContinueOnError)
			flag.CommandLine.SetOutput(io.Discard)
			// Parsed first: an invalid bind stops startup before engine initialization.
			os.Args = []string{"brine", "--bind=invalid", "--" + name + "=synthetic"}
			if err := run(); err == nil {
				t.Fatal("startup continued")
			}
			want := "flag provided but not defined: -" + name
			if err := flag.CommandLine.Parse(os.Args[1:]); err == nil || err.Error() != want {
				t.Fatalf("Parse() = %v, want %q", err, want)
			}
		})
	}
}

// A command has a word first; what starts the server never does.
func TestOnlyAWordFirstIsACommand(t *testing.T) {
	for _, args := range [][]string{{"brine"}, {"brine", "--data-dir", "/data", "--engine", "docker"}, {"brine", "-port", "1", "stacks"}} {
		if isCommand(args) {
			t.Errorf("%v is a command", args)
		}
	}
	if !isCommand([]string{"brine", "stacks", "--json"}) {
		t.Error("stacks is no command")
	}
}

// They are saved before the start can fail, and only their hashes are.
func TestGeneratedCredentialsAreShownWhenTheSignInSettingsAreWrong(t *testing.T) {
	home, err := os.UserHomeDir()
	testutil.OK(t, err)
	home, err = filepath.EvalSymlinks(home)
	testutil.OK(t, err)
	dir, err := os.MkdirTemp(home, ".brine-startup-credentials-")
	testutil.OK(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	cfg := config.Default()
	cfg.DataDir, cfg.AuthPassword, cfg.APIToken = dir, "", ""
	cfg.OIDC.PublicURL = "not an address"
	var shown bytes.Buffer
	if _, err := buildAuth(cfg, &shown); err == nil {
		t.Fatal("a wrong public address was taken")
	}
	if !strings.Contains(shown.String(), "password:") || !strings.Contains(shown.String(), "API token:") {
		t.Fatal("the generated credentials were not shown")
	}
}

func TestGeneratedCredentialsShownOnceAndNotLoggedOrStored(t *testing.T) {
	var logs, shown bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	// Persistent credentials reject writable/symlinked temp ancestry; use a
	// canonical, private service-HOME fixture just like real default state.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	dataDir, err := os.MkdirTemp(home, ".brine-startup-credentials-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dataDir) })
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.AuthPassword = ""
	cfg.APIToken = ""
	if _, err := buildAuth(cfg, &shown); err != nil {
		t.Fatalf("startup credential fixture requires canonical ACL-free HOME ancestry (CI: scripts/ci-test-go.sh): %v", err)
	}
	raw, err := os.ReadFile(cfg.DataDir + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	var secrets []string
	for _, line := range strings.Split(shown.String(), "\n") {
		for _, label := range []string{"  password:  ", "  API token: "} {
			if secret, ok := strings.CutPrefix(line, label); ok {
				secrets = append(secrets, secret)
			}
		}
	}
	if len(secrets) != 2 {
		t.Fatal("password and token were not each shown once")
	}
	for _, secret := range secrets {
		if len(secret) < 20 || strings.Contains(logs.String(), secret) || bytes.Contains(raw, []byte(secret)) {
			t.Fatal("secret is short, logged or stored")
		}
	}
	shown.Reset()
	if _, err := buildAuth(cfg, &shown); err != nil || shown.Len() != 0 {
		t.Fatal("secrets offered again", err)
	}
	// A file this Brine does not know is named, with what to do.
	testutil.OK(t, os.WriteFile(cfg.DataDir+"/credentials.json", append([]byte(`{"from_a_newer_brine":1,`), raw[1:]...), 0o600))
	_, err = buildAuth(cfg, &shown)
	if err == nil || !strings.Contains(err.Error(), "credentials.json is damaged, or a newer Brine wrote it") || !strings.Contains(err.Error(), "docs/upgrading.md") || shown.Len() != 0 {
		t.Fatalf("a newer credentials.json: %v", err)
	}
}
