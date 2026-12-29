//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/orchestrator"
)

// A copy can be cut while the engine makes its helper. Docker goes on making it,
// and makes again a volume that it names and that was deleted, without the label
// that says whose it is.
func TestHostMoveCutWhileTheHelperIsMade(t *testing.T) {
	for _, env := range []string{"DILL_TEST_MOVE_OLD", "DILL_TEST_MOVE_NEW"} {
		t.Run(env, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			s := moveSideOf(t, ctx, env, t.TempDir(), t.TempDir())
			var engine interface {
				orchestrator.MoveEngine
				DeleteVolume(context.Context, string) (string, error)
			}
			var err error
			if s.kind == "podman" {
				engine, err = orchestrator.NewPodmanEngine(ctx, s.socket)
			} else {
				engine, err = orchestrator.NewDockerEngineAt(s.socket)
			}
			if err != nil {
				t.Fatal(err)
			}
			prefix := fmt.Sprintf("dill-it-cut-%d-", time.Now().UnixNano())
			var names []string
			t.Cleanup(func() {
				for _, name := range names {
					_, _ = s.try("rm", "--force", name)
					_, _ = s.try("volume", "rm", name)
				}
			})
			for i := range 80 {
				name := fmt.Sprintf("%s%d", prefix, i)
				names = append(names, name)
				if err := engine.CreateMoveVolume(ctx, name, map[string]string{orchestrator.MoveLabel: "cut"}); err != nil {
					t.Fatal(err)
				}
				cut, stop := context.WithTimeout(ctx, time.Duration(i)*time.Millisecond)
				in, hold := io.Pipe()
				err := engine.RunHelper(cut, orchestrator.HelperSpec{Stack: "cut", Name: name, Image: moveImage, Command: []string{"cat"},
					Mounts: []orchestrator.HelperMount{{Volume: name, Target: "/data"}}}, in, io.Discard)
				stop()
				hold.Close()
				if err == nil {
					t.Fatal("the helper was not cut")
				}
				if kept, err := engine.DeleteVolume(ctx, name); err != nil || kept != "" {
					t.Fatal(i, kept, err)
				}
			}
			time.Sleep(2 * time.Second) // for what the engine may still be doing
			for i, name := range names {
				if s.there(name) {
					t.Errorf("cut after %d ms: the volume is back", i)
				}
				if _, err := s.try("container", "inspect", name); err == nil {
					t.Errorf("cut after %d ms: the helper is left", i)
				}
			}
		})
	}
}
