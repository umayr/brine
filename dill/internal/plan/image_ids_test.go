package plan_test

import (
	"context"
	"errors"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/plan"
)

// sharedImage counts how often each image is asked for.
type sharedImage struct {
	enginetest.Empty
	asked map[string]int
	id    string
	err   error
}

func (s *sharedImage) InspectConfig(_ context.Context, name string) (*orchestrator.LiveConfig, error) {
	service := name[len("stack_"):]
	return &orchestrator.LiveConfig{ID: name, ImageID: "sha256:one", Image: "app:1",
		SystemLabels: map[string]string{"dill.managed": "true", "dill.stack": "stack", "dill.service": service}}, nil
}
func (s *sharedImage) ListStack(context.Context, string) ([]string, error) { return nil, nil }
func (s *sharedImage) LocalImageID(_ context.Context, image, platform string) (string, error) {
	s.asked[image+" "+platform]++
	return s.id, s.err
}

// One plan asks for a reference once. The next one asks again, as the reference
// can name another image by then, and neither keeps a failure nor an absence.
func TestPlanAsksForAnImageOnce(t *testing.T) {
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"a": {Image: "app:1"}, "b": {Image: "app:1"}, "c": {Image: "app:1", Platform: "linux/arm64"},
	}}
	engine := &sharedImage{asked: map[string]int{}, id: "sha256:one"}
	for n := 1; n <= 2; n++ {
		if _, err := plan.Compute(context.Background(), cfg, engine, "stack"); err != nil {
			t.Fatal(err)
		}
		if engine.asked["app:1 "] != n || engine.asked["app:1 linux/arm64"] != n {
			t.Fatalf("plan %d: %v", n, engine.asked)
		}
	}

	engine = &sharedImage{asked: map[string]int{}}
	if _, err := plan.Compute(context.Background(), cfg, engine, "stack"); err != nil || engine.asked["app:1 "] != 2 {
		t.Fatal("absent:", err, engine.asked)
	}
	engine = &sharedImage{asked: map[string]int{}, err: errors.New("unreadable")}
	if _, err := plan.Compute(context.Background(), cfg, engine, "stack"); !errors.Is(err, engine.err) {
		t.Fatal("unreadable:", err)
	}
}
