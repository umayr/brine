package secretfiles

import (
	"context"
	"errors"
	"github.com/umayr/brine/internal/store"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
)

func fakeDill(t *testing.T, body string) (Local, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dill")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$0.argv\"\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	return Local{Runner: dill.New(path), Dir: "/run/dill/secrets"}, path
}

func TestLocalWriterSendsTheValueOnStdinOnly(t *testing.T) {
	l, path := fakeDill(t, "cat > \"$0.stdin\"\nprintf '{\"contract\":\"dill.secrets/1\",\"status\":\"written\"}\\n'\n")
	const value = "SENTINEL-local-value"
	if err := l.Write(context.Background(), "app", Requirement{Name: "db-password", UID: 1, GID: 2, Mode: "0400"}, []byte(value)); err != nil {
		t.Fatal(err)
	}
	argv, _ := os.ReadFile(path + ".argv")
	stdin, _ := os.ReadFile(path + ".stdin")
	if string(stdin) != value || strings.TrimSpace(string(argv)) != "secrets write -p app --name db-password --uid 1 --gid 2 --mode 0400 --secrets-dir /run/dill/secrets" {
		t.Fatalf("argv %q stdin %q", argv, stdin)
	}
}

func TestLocalWriterMapsRefusalsWithoutDillOutput(t *testing.T) {
	const value = "SENTINEL-echoed-value"
	refusal := func(code string, status string) string {
		return "cat >&2\nprintf '{\"contract\":\"dill.secrets/1\",\"error\":\"" + code + "\"}\\n'\nexit " + status + "\n"
	}
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"external":        {refusal("external", "1"), ErrExternal},
		"invalid request": {refusal("invalid_request", "1"), ErrInvalid},
		"unavailable":     {refusal("unavailable", "1"), ErrUnavailable},
		"usage":           {refusal("external", "2"), ErrUnavailable},
		"echo":            {"cat\nexit 1\n", ErrUnavailable},
		"other contract":  {"printf '{\"contract\":\"dill.secrets/2\",\"status\":\"written\"}\\n'\n", ErrUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			l, _ := fakeDill(t, c.body)
			err := l.Write(context.Background(), "app", Requirement{Name: "db-password", Mode: "0400"}, []byte(value))
			if !errors.Is(err, c.want) || strings.Contains(err.Error(), value) {
				t.Fatalf("got %v", err)
			}
		})
	}
}

func TestConflictingRequirementsAreRefused(t *testing.T) {
	a := Requirement{Name: "token", Mode: "0400"}
	b := Requirement{Name: "token", UID: 1, Mode: "0400"}
	var safe *Error
	if _, err := normalize([]Requirement{a, b}); !errors.As(err, &safe) || safe.Reason != "conflicting_grants" {
		t.Fatal(err)
	}
	if got, err := normalize([]Requirement{a, a}); err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
}

func TestEmptyRequirementsSurviveAsAnAppliedRecord(t *testing.T) {
	dir := t.TempDir()
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stacks.Create("example", "value = 1\n"); err != nil {
		t.Fatal(err)
	}
	records := NewStore(dir, stacks)
	if err := records.Submitted("example", "remote:demo", "request", []Requirement{}); err != nil {
		t.Fatal(err)
	}
	if err := records.Succeeded("example", "remote:demo", "request"); err != nil {
		t.Fatal(err)
	}
	required, err := NewStore(dir, stacks).Applied("example", "remote:demo")
	if err != nil || required == nil || len(required) != 0 {
		t.Fatalf("empty record lost: %v %v", required, err)
	}
}
