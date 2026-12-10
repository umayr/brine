//lint:file-ignore SA1012 retired paths must reject even a nil context before doing any work.

package dill

import (
	"context"
	"errors"
	"testing"
)

func TestRetiredEntrypointsRejectWithoutDependencies(t *testing.T) {
	// A retired path must reject even without a context, runner, state or lock.
	// This prevents a future refactor from moving work ahead of the denial.
	var runner *SecretRunner
	var controller *StrictController
	var ordinary *Runner
	for name, call := range map[string]func() error{
		"preview":             func() error { _, e := runner.Preview(nil, "", "", ""); return e },
		"preview locked":      func() error { _, _, e := runner.PreviewLocked(nil, "", "", ""); return e },
		"apply":               func() error { return runner.ApplyActive(nil, "", "", "") },
		"confirm":             func() error { return runner.ConfirmAndApply(nil, "", "", "", "") },
		"confirm locked":      func() error { return runner.ConfirmAndApplyLocked(nil, "", "", "", "") },
		"check active":        func() error { return runner.CheckActive(nil, "", "", "") },
		"check draft":         func() error { return runner.CheckDraft(nil, "", "", "") },
		"check locked":        func() error { return runner.CheckLocked(nil, "", "", "", true) },
		"controller up":       func() error { return controller.Up(nil, "") },
		"controller plan":     func() error { _, e := controller.Plan(nil, ""); return e },
		"controller start":    func() error { return controller.Start(nil, "", false) },
		"controller restart":  func() error { return controller.Start(nil, "", true) },
		"controller validate": func() error { return controller.Validate(nil, "", nil) },
		"discovery":           func() error { return ordinary.CheckSecretCapabilities(context.Background(), "docker") },
	} {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, ErrSecretUnavailable) {
				t.Fatalf("got %v, want retired workflow denial", err)
			}
		})
	}
}
