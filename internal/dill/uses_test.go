//go:build unix

package dill

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
)

// A stand-in for Pkl that keeps count, waits while there is a file named hold
// beside it, and refuses a recipe that says BAD.
const usesPkl = `#!/bin/sh
for last; do :; done
dir=${0%/*}
echo run >> "$0.ran"
while [ -f "$dir/hold" ]; do /bin/sleep 0.02; done
if /usr/bin/grep -q BAD "$last"; then
	printf '–– Pkl Error ––\nBad value.\n' >&2
	exit 1
fi
echo '{"config":{"name":"nas","engine":"docker","services":{"web":{"image":"busybox"}}}}'
`

func TestUsesEvaluatesOneAtATime(t *testing.T) {
	t.Parallel()
	bin := filepath.Join(t.TempDir(), "pkl")
	if err := os.WriteFile(bin, []byte(usesPkl), 0o700); err != nil {
		t.Fatal(err)
	}
	runs := func() int {
		ran, _ := os.ReadFile(bin + ".ran")
		return strings.Count(string(ran), "\n")
	}
	hold := filepath.Join(filepath.Dir(bin), "hold")
	r := inProcessRunner(t, bin)
	r.ResolveStack = func(path string) (store.StackID, string, error) {
		name := filepath.Base(filepath.Dir(path))
		return store.StackID(name), name, nil
	}
	recipe := func(name, text string) string {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "compose.pkl")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	uses := func(ctx context.Context, path string) <-chan error {
		t.Helper()
		copied, err := r.Copy(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		answered := make(chan error, 1)
		go func() {
			defer copied.Close()
			_, err := copied.Uses(ctx)
			answered <- err
		}()
		return answered
	}
	await := func(answered <-chan error) error {
		t.Helper()
		select {
		case err := <-answered:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("no answer")
			return nil
		}
	}

	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	monitoring, media := recipe("monitoring", "a = 1\n"), recipe("media", "a = 1\n")
	first := uses(t.Context(), monitoring)
	for deadline := time.Now().Add(10 * time.Second); runs() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Pkl was never started")
		}
	}
	// The same stack again, and another one that stops waiting.
	again := uses(t.Context(), monitoring)
	ctx, cancel := context.WithCancel(t.Context())
	left := uses(ctx, media)
	time.Sleep(200 * time.Millisecond)
	if runs() != 1 {
		t.Fatalf("%d evaluations at once", runs())
	}
	cancel()
	if err := await(left); !errors.Is(err, context.Canceled) {
		t.Fatalf("the one that left: %v", err)
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(await(first), await(again)); err != nil || runs() != 1 {
		t.Fatalf("%d evaluations of one stack: %v", runs(), err)
	}

	// A deleted stack's answer is not kept.
	r.ForgetUses("monitoring")
	if err := await(uses(t.Context(), monitoring)); err != nil || runs() != 2 {
		t.Fatalf("after it was forgotten: %d evaluations, %v", runs(), err)
	}

	// A failure is told apart from one already known of.
	broken := recipe("broken", "BAD\n")
	if err := await(uses(t.Context(), broken)); err == nil || errors.Is(err, ErrStillUnevaluated) {
		t.Fatalf("a fresh failure: %v", err)
	}
	if err := await(uses(t.Context(), broken)); !errors.Is(err, ErrStillUnevaluated) || runs() != 3 {
		t.Fatalf("the same failure again: %d evaluations, %v", runs(), err)
	}
}
