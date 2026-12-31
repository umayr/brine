// Command brinectl is Brine's command-line tool. It talks to a running Brine
// over its API and needs no engine, Dill or Pkl.
package main

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"syscall"

	"golang.org/x/term"

	"github.com/umayr/brine/internal/cli"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	home, _ := os.UserHomeDir()
	self, _ := os.Executable()
	code := cli.Run(ctx, os.Args[1:], cli.Env{
		Getenv: os.Getenv, Home: home, Self: self, Version: version, In: os.Stdin, Out: os.Stdout, Err: os.Stderr,
		Terminal: term.IsTerminal(int(os.Stdin.Fd())), Secret: secret, Browse: browser(),
	})
	stop()
	os.Exit(code)
}

// secret reads a line from the terminal without showing it, and shows what is
// typed again also when it is interrupted.
func secret(ctx context.Context) (string, error) {
	fd := int(os.Stdin.Fd())
	before, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	type read struct {
		text []byte
		err  error
	}
	got := make(chan read, 1)
	go func() {
		text, err := term.ReadPassword(fd)
		got <- read{text, err}
	}()
	defer os.Stderr.WriteString("\n") // the Enter that was not shown
	select {
	case r := <-got:
		return string(r.text), r.err
	case <-ctx.Done():
		_ = term.Restore(fd, before)
		return "", ctx.Err()
	}
}

// browser opens an address, and is nil where there is no browser to open: the
// output goes to no terminal, the terminal is another machine's, or there is no
// desktop.
func browser() func(string) error {
	if !term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("SSH_CONNECTION") != "" {
		return nil
	}
	name := "open"
	if runtime.GOOS != "darwin" {
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return nil
		}
		name = "xdg-open"
	}
	path, err := exec.LookPath(name)
	if err != nil {
		return nil
	}
	return func(address string) error {
		cmd := exec.Command(path, address)
		if err := cmd.Start(); err != nil {
			return err
		}
		// It may stay as long as the browser does.
		return cmd.Process.Release()
	}
}
