package dill

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// The editor marks what Dill reports, so a variable that is not set has to be
// located where the recipe asks for it, not inside dill:helpers.
func TestInProcessMarksAMissingVariableAtItsUse(t *testing.T) {
	pkl := inProcessPkl(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	recipe := `amends "dill:schema"
import "dill:helpers" as dill

services {
  ["web"] {
    image = "nginx:alpine"
    environment {
      ["TOKEN"] = dill.required("TOKEN")
    }
  }
}
`
	path := inProcessProject(t, inProcessSchema(t), recipe)
	err := inProcessRunner(t, pkl).ValidateContent(ctx, path, recipe)
	var evaluation *EvaluatorError
	if !errors.As(err, &evaluation) {
		t.Fatalf("got %v", err)
	}
	want := Diagnostic{File: "compose.pkl", Line: 8, Message: "The stack needs the variable TOKEN."}
	if !slices.Contains(evaluation.Diagnostics, want) {
		t.Fatalf("diagnostics %+v", evaluation.Diagnostics)
	}
}
