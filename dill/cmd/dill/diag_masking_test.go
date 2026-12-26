package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The secrets subcommands that load a configuration evaluate it privately, so a
// Pkl failure must surface as the fixed "unavailable" code with no diagnostics.
func TestSecretsCommandsMaskEvaluatorDiagnostics(t *testing.T) {
	t.Parallel()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "compose.pkl")
	src := "amends \"" + filepath.ToSlash(schema) + "\"\nconfig { name = \"s\"; services { [\"a\"] { image = 42 } } }\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := t.TempDir()
	for _, command := range []string{"requirements", "status"} {
		t.Run(command, func(t *testing.T) {
			args := []string{command, "-p", "s", "-f", path}
			if command == "status" {
				args = append(args, "--secrets-dir", secrets)
			}
			var out bytes.Buffer
			err := runSecretFiles(context.Background(), commandOptions{}, args, strings.NewReader(""), &out)
			printed := out.String()
			if err != nil {
				printed += err.Error()
			}
			if exitCodeFor(err) != 1 || !strings.Contains(out.String(), `"error":"unavailable"`) {
				t.Fatalf("want unavailable failure, got exit %d: %q", exitCodeFor(err), printed)
			}
			for _, bad := range []string{"diagnostics", "Pkl Error", "pkl eval", "Value: 42", "compose.pkl", dir, "image"} {
				if strings.Contains(printed, bad) {
					t.Fatalf("output exposes %q: %q", bad, printed)
				}
			}
		})
	}
}
