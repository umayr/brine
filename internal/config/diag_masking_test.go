package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// failingConfig writes a configuration that Pkl rejects with a type error in
// the user file, so an unmasked path would yield diagnostics.
func failingConfig(t *testing.T) string {
	t.Helper()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	src := "amends \"" + filepath.ToSlash(schema) + "\"\nconfig { name = \"s\"; services { [\"a\"] { image = 42 } } }\n"
	if err := os.WriteFile(path, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func assertNoEvaluatorDetail(t *testing.T, err error, path string) {
	t.Helper()
	for _, bad := range []string{"Pkl Error", "pkl eval failed", path, filepath.Dir(path), "Value: 42", "image"} {
		if strings.Contains(err.Error(), bad) {
			t.Fatalf("error exposes %q: %v", bad, err)
		}
	}
}

func TestDiagnosticsAbsentOnMaskedEvaluation(t *testing.T) {
	path := failingConfig(t)

	// Control: the unmasked path does carry diagnostics for this file.
	_, err := Load(context.Background(), path)
	var plain *EvaluatorError
	if !errors.As(err, &plain) || len(plain.Diagnostics) == 0 {
		t.Fatalf("control lacks diagnostics: %v", err)
	}

	t.Run("secret private", func(t *testing.T) {
		_, err := Load(WithPrivateEvaluation(context.Background()), path)
		var evaluator *EvaluatorError
		if !errors.Is(err, ErrSecretUnavailable) || errors.As(err, &evaluator) {
			t.Fatalf("want only ErrSecretUnavailable, got %#v", err)
		}
		assertNoEvaluatorDetail(t, err, path)
	})

	t.Run("machine", func(t *testing.T) {
		_, err := LoadForImageLock(context.Background(), path)
		var evaluator *EvaluatorError
		if !errors.As(err, &evaluator) {
			t.Fatalf("machine evaluation: %#v", err)
		}
		// Machine evaluation replaces the error with a fixed evaluator failure.
		if len(evaluator.Diagnostics) != 0 || evaluator.Error() != "Configuration evaluator failed." {
			t.Fatalf("machine evaluator error carries detail: %#v", evaluator)
		}
		assertNoEvaluatorDetail(t, err, path)
	})

	t.Run("secret private and machine", func(t *testing.T) {
		ctx := WithMachineEvaluation(WithPrivateEvaluation(context.Background()))
		_, err := Load(ctx, path)
		var evaluator *EvaluatorError
		if !errors.Is(err, ErrSecretUnavailable) || errors.As(err, &evaluator) {
			t.Fatalf("want only ErrSecretUnavailable, got %#v", err)
		}
	})
}
