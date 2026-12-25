package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

// interruptedExit is the exit code of a command that runs until it is
// interrupted, as a shell gives it for Ctrl-C.
const interruptedExit = 130

// interruptible returns a context that the first Ctrl-C or SIGTERM ends, so that
// a command starts nothing new and sees through what it has begun. The second
// one ends Dill at once.
func interruptible() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	var note *time.Timer
	noted := make(chan struct{})
	unwatch := context.AfterFunc(ctx, func() {
		defer close(noted)
		stop()
		note = time.AfterFunc(time.Second, func() {
			fmt.Fprintln(os.Stderr, "dill: finishing what has begun; press Ctrl-C again to end at once")
		})
	})
	return ctx, func() {
		if !unwatch() {
			<-noted
			note.Stop()
		}
		stop()
	}
}

// endWith has the end of its context ask a child to end, and not kill it.
func endWith(c *exec.Cmd) {
	c.Cancel = func() error {
		// Windows cannot deliver SIGTERM.
		if err := c.Process.Signal(syscall.SIGTERM); err != nil {
			return c.Process.Kill()
		}
		return nil
	}
}

// interruptibleReader is a reader, such as a terminal, that ctx ends. What
// it waits for then is lost.
type interruptibleReader struct {
	ctx context.Context
	in  io.Reader
}

func (r interruptibleReader) Read(p []byte) (int, error) {
	type read struct {
		data []byte
		err  error
	}
	done := make(chan read, 1)
	go func() {
		buf := make([]byte, len(p))
		n, err := r.in.Read(buf)
		done <- read{buf[:n], err}
	}()
	select {
	case got := <-done:
		defer clear(got.data) // it can be a secret
		return copy(p, got.data), got.err
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	}
}
