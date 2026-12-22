//go:build !linux && !darwin

package git

import (
	"context"
	"errors"
	"os"
	"os/exec"
)

func ownGroup(*exec.Cmd) {}

func (r *Runner) runClone(ctx context.Context, args ...string) error {
	return errors.New("bounded Git clone is unsupported on this platform")
}

type holdKey struct{}

type hold struct {
	file *os.File
	cut  bool
}

func holdCheckout(ctx context.Context, _ string) (context.Context, func(), error) {
	return ctx, func() {}, nil
}
