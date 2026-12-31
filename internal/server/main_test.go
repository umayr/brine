package server

import (
	"context"
	"os"
	"regexp"
	"testing"

	"github.com/umayr/brine/internal/auth/rounds"
	"github.com/umayr/brine/internal/cli"
)

// config.Default places the data directory, and so the always-on audit log,
// under the home directory. Tests must never write to a developer's real home.
// The CI-generated private HOME is kept: some tests require it.
func TestMain(m *testing.M) {
	// The git that a test runs asks brinectl for the token, which is then this
	// program: see person.run.
	if len(os.Args) > 1 && os.Args[1] == "git-credential" {
		home, _ := os.UserHomeDir()
		os.Exit(cli.Run(context.Background(), os.Args[1:], cli.Env{Getenv: os.Getenv, Home: home, Version: "test", In: os.Stdin, Out: os.Stdout, Err: os.Stderr}))
	}
	rounds.Few()
	if !regexp.MustCompile(`^/brine-go-test-home\.[A-Za-z0-9]{8}$`).MatchString(os.Getenv("HOME")) {
		home, err := os.MkdirTemp("", "brine-server-test-home-")
		if err != nil {
			panic(err)
		}
		os.Setenv("HOME", home)
		code := m.Run()
		os.RemoveAll(home)
		os.Exit(code)
	}
	os.Exit(m.Run())
}
