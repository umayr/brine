//go:build unix

// Command helper is what a container with secret variables starts with:
//
//	helper VARIABLE=secret=/path/to/file ... -- command [argument ...]
//
// It sets each variable to what its file holds, less one trailing newline, and
// becomes the command, which keeps its process ID, user and signals. No
// message holds a value.
//
// It uses the standard library only, and changes to it change the file that
// containers mount.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

func main() {
	argv, err := setVariables(os.Args[1:])
	if err != nil {
		fail(126, err)
	}
	path, err := exec.LookPath(argv[0])
	// A command found through a relative PATH entry runs, as the engine would run it.
	if err != nil && !errors.Is(err, exec.ErrDot) {
		fail(127, err)
	}
	fail(126, fmt.Errorf("exec %s: %w", argv[0], syscall.Exec(path, argv, os.Environ())))
}

func fail(code int, err error) {
	fmt.Fprintln(os.Stderr, "dill:", err)
	os.Exit(code)
}

// setVariables sets the variables that args name and returns the command after them.
func setVariables(args []string) ([]string, error) {
	for i, arg := range args {
		if arg == "--" {
			if i+1 == len(args) {
				break
			}
			return args[i+1:], nil
		}
		variable, rest, _ := strings.Cut(arg, "=")
		secret, path, ok := strings.Cut(rest, "=")
		if !ok {
			return nil, fmt.Errorf("%q does not name a variable, a secret and a file", arg)
		}
		value, err := os.ReadFile(path)
		if err != nil {
			var cause *fs.PathError
			if errors.As(err, &cause) {
				err = cause.Err
			}
			hint := ""
			if errors.Is(err, fs.ErrPermission) {
				hint = " (give the grant the uid that the container runs as)"
			}
			return nil, fmt.Errorf("secret %s: cannot read %s: %w%s", secret, path, err, hint)
		}
		value = bytes.TrimSuffix(value, []byte("\n"))
		if bytes.IndexByte(value, 0) >= 0 {
			return nil, fmt.Errorf("secret %s holds a NUL byte, which a variable cannot", secret)
		}
		if err := os.Setenv(variable, string(value)); err != nil {
			return nil, fmt.Errorf("secret %s: cannot set %s: %w", secret, variable, err)
		}
	}
	return nil, errors.New("there is no command to run")
}
