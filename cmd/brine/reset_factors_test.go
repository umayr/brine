package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/config"
)

func TestResetSecondFactor(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// Private all the way up, as a data folder has to be.
	dir, err := os.MkdirTemp(home, ".brine-factors-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	file := filepath.Join(dir, "factors.json")
	run := func(args ...string) (string, error) {
		cfg := &config.Config{}
		fs := flag.NewFlagSet("brine", flag.ContinueOnError)
		fs.StringVar(&cfg.DataDir, "data-dir", "", "")
		fs.StringVar(&cfg.AuditDir, "audit-dir", "", "")
		fs.String("port", "", "")
		fs.Bool("reset-second-factor", false, "")
		if err := fs.Parse(append([]string{"--reset-second-factor"}, args...)); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := resetSecondFactor(fs, cfg, &out)
		return out.String(), err
	}
	for _, args := range [][]string{nil, {"--data-dir", dir, "--port", "1"}} {
		if _, err := run(args...); err == nil {
			t.Error("ran with", args)
		}
	}
	if out, err := run("--data-dir", dir); err != nil || !strings.Contains(out, "no second factor") {
		t.Fatal(out, err)
	}
	// A damaged file is what may have locked the owner out.
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	held, err := lockInstance(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run("--data-dir", dir); err == nil {
		t.Fatal("ran beside a running Brine")
	}
	held.Close()
	out, err := run("--data-dir", dir)
	if err != nil || !strings.Contains(out, "were removed") || !strings.Contains(out, "must have a factor") {
		t.Fatal(out, err)
	}
	left, err := os.ReadFile(file)
	if err != nil || strings.Join(strings.Fields(string(left)), "") != `{"required":true}` {
		t.Fatalf("left %s %v", left, err)
	}
	trail, err := os.ReadFile(filepath.Join(dir, "audit", "audit.jsonl"))
	if err != nil || !strings.Contains(string(trail), `"second-factor.reset"`) {
		t.Fatalf("not in the audit log: %s %v", trail, err)
	}
}
