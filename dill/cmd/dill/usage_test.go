package main

import (
	"context"
	"errors"
	"flag"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestHelpIsNotAFailure(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"-h"}, {"up", "--help"}, {"validate", "-h"}} {
		if err := run(args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	if err := run([]string{"--no-such-flag"}); exitCodeFor(err) != 2 {
		t.Errorf("an unknown flag: %v", err)
	}
}

// dill alone deploys nothing, whatever recipe is there.
func TestNoCommandShowsTheHelp(t *testing.T) {
	withTestRuntime(t, nil, testConfig(), func() {
		engineFactory = func(context.Context, string, string) (orchestrator.Engine, error) {
			t.Error("an engine was opened")
			return nil, errors.New("opened")
		}
		for _, args := range [][]string{nil, {}} {
			out, help, err := captureCommand(t, "", func() error { return run(args) })
			if err != nil || out != "" || !strings.Contains(help, "Usage: dill [flags] <command>") || !strings.Contains(help, "-dry-run") {
				t.Errorf("%v\n%s%s", err, out, help)
			}
		}
		for _, args := range [][]string{{"-f", "other.pkl"}, {"--dry-run"}, {"--yes", "--timeout", "1m"}, {"--force-recreate", "--engine", "docker"}, {"--env-file", "none"}, {"--prune"}} {
			_, _, err := captureCommand(t, "", func() error { return run(args) })
			if exitCodeFor(err) != 2 || !strings.Contains(err.Error(), "dill up") {
				t.Errorf("%q: %v", args, err)
			}
		}
	})
}

// The help names the stack-name flag once; its older spellings still work.
func TestStackNameSpellings(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"up", "--help"}, {"validate", "-h"}} {
		_, help, err := captureCommand(t, "", func() error { return run(args) })
		if err != nil || !strings.Contains(help, "-p value") || !strings.Contains(help, "-env-file") {
			t.Errorf("%q: %v\n%s", args, err, help)
		}
		if strings.Contains(help, "-stack-name") || strings.Contains(help, "-project-name") {
			t.Errorf("%q lists an older spelling:\n%s", args, help)
		}
	}
	for _, name := range []string{"-p", "-stack-name", "--project-name"} {
		var o commandOptions
		fs := flag.NewFlagSet("", flag.ContinueOnError)
		addStackFlags(fs, &o)
		if err := fs.Parse([]string{name, "demo"}); err != nil || o.StackName != "demo" || !o.StackNameSet {
			t.Errorf("%s: %+v, %v", name, o, err)
		}
	}
}

// Without a recipe each command says so, in place of Pkl's error.
func TestNoRecipeIsSaidPlainly(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{"up"}, {"validate"}, {"validate", "--format", "json"}, {"plan"}, {"config"}, {"fmt"}, {"down"}} {
		err := run(args)
		var usage usageError
		if !errors.As(err, &usage) || !strings.Contains(usage.msg, "there is no compose.pkl") || exitCodeFor(err) != 2 {
			t.Errorf("%q: %v", args, err)
		}
	}
}
