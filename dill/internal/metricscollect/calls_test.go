package metricscollect

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/metricsmodel"
)

func TestCallBudgetCancellationBeforeAndAfterAdmission(t *testing.T) {
	upstream := upstreamBudget{callsLeft: 1}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := ReadBudget{ctx: ctx, upstream: &upstream}
	unexpected := func(context.Context) error {
		t.Fatal("canceled operation unexpectedly started")
		return nil
	}
	if err := b.Do(unexpected); err != context.Canceled || upstream.callsLeft != 1 || upstream.breach != nil {
		t.Fatalf("cancellation before admission: err=%v remaining=%d breach=%v", err, upstream.callsLeft, upstream.breach)
	}

	ctx, cancel = context.WithTimeout(context.Background(), CallTimeout)
	defer cancel()
	b.ctx = ctx
	if err := b.Do(func(callCtx context.Context) error {
		if callCtx != ctx || upstream.callsLeft != 0 {
			t.Fatal("operation did not receive the budget context or was not charged before invocation")
		}
		cancel()
		return callCtx.Err()
	}); err != context.Canceled || upstream.callsLeft != 0 || upstream.breach != nil {
		t.Fatalf("cancellation after admission: err=%v remaining=%d breach=%v", err, upstream.callsLeft, upstream.breach)
	}
	// Cancellation takes precedence over exhaustion at zero remaining. A
	// canceled follow-up is neither started nor treated as a budget breach.
	if err := b.Do(unexpected); err != context.Canceled || upstream.callsLeft != 0 || upstream.breach != nil {
		t.Fatalf("canceled follow-up: err=%v remaining=%d breach=%v", err, upstream.callsLeft, upstream.breach)
	}
}

func TestSharedCallBudgetFullScrapeAndOverspend(t *testing.T) {
	for _, mode := range []string{"exact", "extra_binding_read", "declared_double_cost", "unknown_cost", "extra_final_sample_read"} {
		t.Run(mode, func(t *testing.T) {
			var attempts, starts int
			ids := make([]metricsmodel.ContainerIdentity, MaxSamples)
			for i := range ids {
				ids[i] = owned(i)
			}
			operation := func(b ReadBudget) error {
				attempts++
				return b.Do(func(context.Context) error { starts++; return nil })
			}
			c := New(func(_ context.Context, b ReadBudget, _ string) (BoundSources, error) {
				if err := operation(b); err != nil {
					return BoundSources{}, err
				}
				if mode == "extra_binding_read" {
					if err := operation(b); err != nil {
						return BoundSources{}, err
					}
				}
				limit := 1
				if mode == "declared_double_cost" {
					limit = 2
				} else if mode == "unknown_cost" {
					limit = 0
				}
				return BoundSources{
					Host: newHostMemorySource(true, func(context.Context) (io.ReadCloser, error) {
						attempts++
						starts++
						return io.NopCloser(strings.NewReader(goodMeminfo)), nil
					}),
					Inventory: func(ctx context.Context, b ReadBudget, limit int) (Inventory, error) {
						if err := operation(b); err != nil {
							return Inventory{}, err
						}
						return inventory(ids...)(ctx, b, limit)
					},
					MemoryCallLimit: limit, Memory: func(ctx context.Context, b ReadBudget, id metricsmodel.ContainerIdentity) (metricsmodel.ContainerMemoryObservation, error) {
						if err := operation(b); err != nil {
							t.Fatalf("unexpected budget refusal: %v", err)
						}
						if id == ids[len(ids)-1] && mode == "extra_final_sample_read" {
							if err := operation(b); err != ErrCallBudget {
								t.Fatalf("extra sample attempt err=%v, want ErrCallBudget", err)
							}
							// Even swallowing the error cannot preserve the valid host.
						}
						return memory(ctx, b, id)
					},
				}, nil
			})
			s, err := c.Collect(context.Background(), daemonID)
			wantAttempts, wantStarts := MaxUpstreamCalls, MaxUpstreamCalls
			switch mode {
			case "extra_binding_read":
				wantAttempts, wantStarts = 4, 4
				if err != nil {
					t.Fatal(err)
				}
				checkMeasurements(t, s, true, reading(MaxSamples), metricsmodel.UintReading{})
			case "declared_double_cost", "unknown_cost":
				wantAttempts, wantStarts = 3, 3
				if err != nil {
					t.Fatal(err)
				}
				checkMeasurements(t, s, true, reading(MaxSamples), metricsmodel.UintReading{})
			case "extra_final_sample_read":
				wantAttempts++
				unavailable(t, s, err)
			default:
				if err != nil || !s.Usable() {
					t.Fatalf("exact call cap: %v", err)
				}
				checkMeasurements(t, s, true, reading(MaxSamples), reading(MaxSamples*42))
			}
			if attempts != wantAttempts || starts != wantStarts {
				t.Fatalf("attempts=%d starts=%d, want %d and %d", attempts, starts, wantAttempts, wantStarts)
			}
		})
	}
}
