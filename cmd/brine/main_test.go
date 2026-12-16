package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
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

func TestGeneratedCredentialsNotLogged(t *testing.T) {
	var output bytes.Buffer
	old := log.Writer()
	log.SetOutput(&output)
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
	if _, err := buildAuth(cfg); err != nil {
		t.Fatalf("startup credential fixture requires canonical ACL-free HOME ancestry (CI: scripts/ci-test-go.sh): %v", err)
	}
	raw, err := os.ReadFile(cfg.DataDir + "/credentials.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{"password:", "api token:"} {
		if strings.Contains(output.String(), marker) {
			t.Fatal("credentials logged")
		}
	}
	var creds struct {
		Password string `json:"password"`
		APIToken string `json:"api_token"`
	}
	if err := json.Unmarshal(raw, &creds); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{creds.Password, creds.APIToken} {
		if secret == "" || strings.Contains(output.String(), secret) {
			t.Fatal("missing or logged credential")
		}
	}
}

func TestRetiredSSHAndRevealFlagsFailWithExplanation(t *testing.T) {
	for _, arg := range []string{"-remote-forward-dir", "--remote-forward-dir=/x", "--remote-reveal-enabled", "-remote-reveal-seed-path=/s", "--remote-reveal-audit-dir"} {
		err := rejectRetiredFlags([]string{"--port", "1", arg})
		if err == nil || !strings.Contains(err.Error(), "was removed") || !strings.Contains(err.Error(), "HTTPS") {
			t.Fatalf("%s: %v", arg, err)
		}
	}
	for _, args := range [][]string{{"--remote-enabled", "--remote-registry-dir=/r"}, {"--", "--remote-forward-dir"}, {"/remote-forward-dir"}, {"x=-remote-forward-dir"}} {
		if err := rejectRetiredFlags(args); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
}
