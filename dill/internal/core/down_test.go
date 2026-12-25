package core_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
)

type downFake struct {
	enginetest.Empty
	calls  []string
	bad    bool
	fail   error
	cancel context.CancelFunc
}

func (f *downFake) ListStack(ctx context.Context, stack string) ([]string, error) {
	f.calls = append(f.calls, "list")
	return []string{"a", "b"}, nil
}
func (f *downFake) InspectConfig(ctx context.Context, name string) (*core.LiveConfig, error) {
	f.calls = append(f.calls, "inspect:"+name)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	stack := "stack"
	if f.bad && name == "a" {
		stack = "other"
	}
	return &core.LiveConfig{ID: name + "-id", SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": stack, "dill.service": name}}, nil
}
func (f *downFake) StopService(ctx context.Context, id string) error {
	f.calls = append(f.calls, "stop:"+id)
	if f.cancel != nil {
		f.cancel()
	}
	return f.fail
}
func (f *downFake) RemoveService(ctx context.Context, id string) error {
	f.calls = append(f.calls, "remove:"+id)
	return f.fail
}

// A container that is not the stack's own stops a down before it changes
// anything; one that fails leaves the others to go.
func TestDownRefusesAsAWholeAndReportsPartial(t *testing.T) {
	f := &downFake{bad: true}
	if _, err := core.Down(context.Background(), f, "stack", nil); !errors.Is(err, orchestrator.ErrOwnershipConflict) || !slices.Equal(f.calls, []string{"list", "inspect:a"}) {
		t.Fatal(err, f.calls)
	}
	f = &downFake{fail: errors.New("failed")}
	if _, err := core.Down(context.Background(), f, "stack", nil); !errors.Is(err, f.fail) ||
		!slices.Equal(f.calls, []string{"list", "inspect:a", "inspect:b", "inspect:a", "stop:a-id", "inspect:b", "stop:b-id"}) {
		t.Fatal(err, f.calls)
	}
}
func TestConfiguredDownUsesDependentFirstOrder(t *testing.T) {
	cfg := &core.Config{Services: map[string]*core.Service{
		// The live names still belong to these services after a config rename.
		"a": {ContainerName: "new-a"}, "b": {ContainerName: "new-b", DependsOn: []string{"a"}},
	}}
	for _, failure := range []error{nil, errors.New("busy")} {
		f := &downFake{fail: failure}
		_, err := core.DownWithConfig(context.Background(), f, "stack", cfg, nil)
		if !errors.Is(err, failure) {
			t.Fatalf("failure=%v err=%v", failure, err)
		}
		removedB := slices.Index(f.calls, "remove:b-id")
		stoppedA := slices.Index(f.calls, "stop:a-id")
		if failure == nil && (removedB < 0 || stoppedA <= removedB) || failure != nil && (removedB >= 0 || stoppedA >= 0) {
			t.Fatalf("failure=%v calls=%v", failure, f.calls)
		}
	}
}

func TestDownCancellationAndEmptyStack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := &downFake{cancel: cancel}
	result, err := core.Down(ctx, f, "stack", nil)
	if !errors.Is(err, context.Canceled) || len(result.Events) == 0 {
		t.Fatalf("result %#v err %v", result, err)
	}
	for _, call := range f.calls {
		if call == "remove:a-id" || call == "stop:b-id" {
			t.Fatalf("mutation after cancellation: %v", f.calls)
		}
	}
	f = &downFake{}
	if _, err := core.Down(context.Background(), f, "", nil); err == nil || len(f.calls) != 0 {
		t.Fatalf("empty stack: %v %v", err, f.calls)
	}
}
