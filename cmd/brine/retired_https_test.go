package main

import (
	"bytes"
	"flag"
	"log"
	"os"
	"strings"
	"testing"
)

func parseRetired(t *testing.T, args ...string) (*retiredHTTPSFlags, []string) {
	t.Helper()
	flags := flag.NewFlagSet("synthetic", flag.ContinueOnError)
	r := registerRetiredHTTPSFlags(flags)
	if err := flags.Parse(args); err != nil {
		t.Fatal(err)
	}
	return r, flags.Args()
}

// A Brine started with the HTTPS settings still starts, and says once that
// each is ignored.
func TestHTTPSSettingsAreIgnoredWithALine(t *testing.T) {
	var out bytes.Buffer
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	r, rest := parseRetired(t, "--remote-enabled", "--remote-timeout", "30s", "--remote-deploy-credentials", "/synthetic/creds",
		"--restart-metadata-enabled=true", "--restart-metadata-enrollment", "a=b", "--restart-metadata-enrollment", "c=d", "next")
	if len(rest) != 1 || rest[0] != "next" {
		t.Fatalf("a bool setting took the next argument: %v", rest)
	}
	if err := r.check(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"remote-enabled", "remote-timeout", "remote-deploy-credentials", "restart-metadata-enabled", "restart-metadata-enrollment"} {
		if n := strings.Count(out.String(), "--"+name+" is ignored"); n != 1 {
			t.Errorf("--%s logged %d times", name, n)
		}
	}
	if strings.Contains(out.String(), "/synthetic/creds") {
		t.Error("a setting's value was logged")
	}
}

// The commands that only worked on HTTPS targets fail: running one and
// starting normally would suggest it did something.
func TestHTTPSCommandsFail(t *testing.T) {
	for _, args := range [][]string{{"--init-remote-registry"}, {"--remote-deploy-binding", "edge"}} {
		r, _ := parseRetired(t, args...)
		if err := r.check(); err == nil || !strings.Contains(err.Error(), "was removed with HTTPS targets") {
			t.Errorf("%v: %v", args, err)
		}
	}
	if r, _ := parseRetired(t); r.check() != nil {
		t.Error("no retired flag, but a refusal")
	}
}
