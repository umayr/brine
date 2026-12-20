package main

import (
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/config"
)

func TestMetricsHistoryFlags(t *testing.T) {
	root := t.TempDir()
	data, history := filepath.Join(root, "data"), filepath.Join(root, "history")
	for _, d := range []string{data, history} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	parse := func(args ...string) *config.Config {
		t.Helper()
		cfg := &config.Config{DataDir: data}
		flags := flag.NewFlagSet("brine", flag.ContinueOnError)
		registerMetricsHistoryFlags(flags, cfg)
		if err := flags.Parse(args); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	if dir, err := parse().MetricsHistoryFolder(); err != nil || dir != "" {
		t.Fatalf("history is on by default: %q %v", dir, err)
	}
	if dir, err := parse("--metrics-history-enabled").MetricsHistoryFolder(); err != nil || dir != data {
		t.Fatalf("default folder: %q %v", dir, err)
	}
	if dir, err := parse("--metrics-history-enabled", "--metrics-history-dir", history, "--metrics-history-max-pages", "1024").MetricsHistoryFolder(); err != nil || dir != history {
		t.Fatalf("named folder: %q %v", dir, err)
	}
	for _, args := range [][]string{
		{"--metrics-history-dir", history},
		{"--metrics-history-max-pages", "1024"},
		{"--metrics-history-enabled", "--metrics-history-max-pages", "-1"},
		{"--metrics-history-enabled", "--metrics-history-dir", "relative"},
		{"--metrics-history-enabled", "--metrics-history-dir", filepath.Join(root, "missing")},
	} {
		if _, err := parse(args...).MetricsHistoryFolder(); err == nil {
			t.Fatalf("%v accepted", args)
		}
	}
	if entries, err := os.ReadDir(history); err != nil || len(entries) != 0 {
		t.Fatal("reading the flags created a file")
	}
}
