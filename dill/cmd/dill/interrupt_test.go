package main

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The first signal ends the context, and the second one the process.
func TestSecondInterruptEndsAtOnce(t *testing.T) {
	t.Parallel()
	if os.Getenv("DILL_TEST_INTERRUPT") != "" {
		ctx, stop := interruptible()
		defer stop()
		os.Stdout.WriteString("ready\n")
		<-ctx.Done()
		time.Sleep(time.Minute)
		return
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
		child := exec.Command(os.Args[0], "-test.run=^TestSecondInterruptEndsAtOnce$")
		child.Env = append(os.Environ(), "DILL_TEST_INTERRUPT=1")
		out, err := child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		notes, err := child.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		_ = child.Process.Signal(sig)
		// Still there a second later, which is when it says so.
		if note, err := bufio.NewReader(notes).ReadString('\n'); err != nil || !strings.Contains(note, "finishing") {
			t.Fatalf("%q %v", note, err)
		}
		_ = child.Process.Signal(sig)
		var exit *exec.ExitError
		if err := child.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != sig {
			t.Fatalf("%v: %v", sig, err)
		}
	}
}

// A prompt nobody answers does not hold an interrupted command.
func TestInterruptEndsAReadThatWaits(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	silent, _ := io.Pipe()
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, err := io.ReadAll(interruptibleReader{ctx, silent}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(interruptibleReader{context.Background(), strings.NewReader("whole")}); err != nil || string(got) != "whole" {
		t.Fatalf("%q %v", got, err)
	}
}
