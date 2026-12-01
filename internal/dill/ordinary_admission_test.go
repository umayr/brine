package dill

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func TestOrdinaryActionsShareSourceAndProtectionAdmission(t *testing.T) {
	denied := errors.New("synthetic admission denied")
	actions := map[string]func(*Runner) error{
		"up":      func(r *Runner) error { return r.Up(context.Background(), "/synthetic/compose.pkl", nil) },
		"start":   func(r *Runner) error { return r.Start(context.Background(), "/synthetic/compose.pkl", nil) },
		"restart": func(r *Runner) error { return r.Restart(context.Background(), "/synthetic/compose.pkl", nil) },
		"plan":    func(r *Runner) error { _, err := r.Plan(context.Background(), "/synthetic/compose.pkl"); return err },
	}
	for name, action := range actions {
		for _, failure := range []string{"source", "retired", "protection"} {
			t.Run(name+"/"+failure, func(t *testing.T) {
				var calls []string
				r := New("/must-not-execute")
				r.CheckSource = func(string) error {
					calls = append(calls, "source")
					if failure == "source" {
						return denied
					}
					return nil
				}
				r.BeforeLegacyAction = func(context.Context, string) error {
					calls = append(calls, "protection")
					return denied
				}
				wantErr := denied
				wantCalls := []string{"source"}
				if failure == "retired" {
					r.StrictActions = preflightStrictStub{}
					wantErr = ErrSecretUnavailable
				}
				if failure == "protection" {
					wantCalls = append(wantCalls, "protection")
				}
				if err := action(r); !errors.Is(err, wantErr) {
					t.Fatalf("got %v, want %v", err, wantErr)
				}
				if !reflect.DeepEqual(calls, wantCalls) {
					t.Fatalf("admission order: got %v, want %v", calls, wantCalls)
				}
			})
		}
	}
}
