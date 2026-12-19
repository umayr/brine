package dill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Dill exits 1 for an invalid file and 2 for invalid input, with its verdict
// as JSON on stdout. The verdict is what Brine shows, located when Dill
// located it; anything else stays a failure to run.
func TestValidateReadsTheVerdictWhateverTheExit(t *testing.T) {
	const located = `{"valid":false,"kind":"evaluator_failure","error":"pkl eval failed: synthetic","diagnostics":[{"file":"stack.pkl","line":3,"message":"synthetic problem"}]}`
	for _, c := range []struct {
		name, stdout, stderr string
		exit                 int
		check                func(error) bool
	}{
		{"valid", `{"valid":true}`, "", 0, func(err error) bool { return err == nil }},
		{"invalid, exit 1", located, "ERRO fatal err=synthetic", 1, func(err error) bool {
			var ev *EvaluatorError
			return errors.As(err, &ev) && ev.Message == "pkl eval failed: synthetic" && len(ev.Diagnostics) == 1 && ev.Diagnostics[0].Line == 3
		}},
		{"invalid input, exit 2", `{"valid":false,"kind":"invalid_input","error":"service \"b\" duplicates service \"a\""}`, "ERRO fatal", 2, func(err error) bool {
			var ev *EvaluatorError
			return err != nil && !errors.As(err, &ev) && err.Error() == `service "b" duplicates service "a"`
		}},
		{"invalid, exit 0", located, "", 0, func(err error) bool {
			var ev *EvaluatorError
			return errors.As(err, &ev)
		}},
		{"a failed exit claiming valid", `{"valid":true}`, "synthetic crash", 1, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "synthetic crash")
		}},
		{"another exit", located, "synthetic crash", 3, func(err error) bool {
			var ev *EvaluatorError
			return err != nil && !errors.As(err, &ev) && strings.Contains(err.Error(), "synthetic crash")
		}},
		{"no verdict", "not json", "synthetic crash", 1, func(err error) bool {
			return err != nil && strings.Contains(err.Error(), "synthetic crash")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			script := filepath.Join(dir, "fake-dill")
			body := "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' '" + strings.ReplaceAll(c.stdout, "'", `'\''`) + "'\n"
			if c.stderr != "" {
				body += "printf '%s\\n' '" + c.stderr + "' >&2\n"
			}
			body += "exit " + string(rune('0'+c.exit)) + "\n"
			if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
			r := New(script)
			r.Engine = "docker"
			r.ResolveStack = func(string) (string, error) { return "synthetic", nil }
			r.Socket = filepath.Join(dir, "nonexistent-synthetic.sock")
			path := filepath.Join(dir, "stack.pkl")
			if err := r.Validate(context.Background(), path); !c.check(err) {
				t.Errorf("file: %#v", err)
			}
			if err := r.ValidateContent(context.Background(), path, "config {}\n"); !c.check(err) {
				t.Errorf("draft: %#v", err)
			}
		})
	}
}
