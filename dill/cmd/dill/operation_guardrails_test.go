package main

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestOperationUpGuardrailComposition(t *testing.T) {
	for _, flags := range [][]string{{"--no-prune"}} {
		t.Run(strings.Join(flags, "/"), func(t *testing.T) {
			e := newDisposableUpEngine()
			withTestRuntime(t, e, disposableConfig(), func() {
				result, code, stderr := captureOperation(t, "", operationArgs("up", "docker", append([]string{"-p", "test"}, flags...)...))
				if code != 0 || result.Outcome != "succeeded" || result.Effects != "complete" || stderr != "" {
					t.Fatalf("result=%+v code=%d stderr=%q", result, code, stderr)
				}
				for _, event := range e.events {
					if strings.HasPrefix(event, "remove:") || strings.HasPrefix(event, "stop:") {
						t.Fatalf("orphan pruned: %v", e.events)
					}
				}
			})
		})
	}
}

type noEnforcerEngine struct{ *preMutationEngine }

func (e *noEnforcerEngine) DisposableImage(context.Context, string) (string, []string, error) {
	return "prepared-image", nil, nil
}
func (e *noEnforcerEngine) PreviewResources(context.Context, string, []string) ([]orchestrator.PreviewResource, error) {
	return []orchestrator.PreviewResource{{Kind: "network", Name: "test"}, {Kind: "volume", Name: "test_data"}}, nil
}

func TestOperationGuardrailFlagsAreUpOnlyBeforeAccess(t *testing.T) {
	withTestRuntime(t, newFakeEngine(), testConfig(), func() {
		configLoader = func(context.Context, string) (*config.DillConfig, error) {
			t.Fatal("loaded unsupported guardrail invocation")
			return nil, nil
		}
		for _, flag := range []string{"--no-prune", "--no-prune=false", "--alpha-disposable"} {
			result, code, stderr := captureOperation(t, "", operationArgs("rm", "docker", flag))
			if code != 2 || result.Effects != "none" || stderr != "" {
				t.Fatalf("result=%+v code=%d stderr=%q", result, code, stderr)
			}
		}
	})
}
