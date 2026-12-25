package main

import (
	"errors"
	"strings"
	"testing"
)

func TestHelpIsNotAFailure(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"up", "--help"}, {"validate", "-h"}} {
		if err := run(args); err != nil {
			t.Errorf("%q: %v", args, err)
		}
	}
	if err := run([]string{"--no-such-flag"}); exitCodeFor(err) != 2 {
		t.Errorf("an unknown flag: %v", err)
	}
}

// Without a recipe each command says so, in place of Pkl's error.
func TestNoRecipeIsSaidPlainly(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, args := range [][]string{{}, {"up"}, {"validate"}, {"validate", "--format", "json"}, {"plan"}, {"config"}, {"fmt"}, {"down"}} {
		err := run(args)
		var usage usageError
		if !errors.As(err, &usage) || !strings.Contains(usage.msg, "there is no compose.pkl") || exitCodeFor(err) != 2 {
			t.Errorf("%q: %v", args, err)
		}
	}
}
