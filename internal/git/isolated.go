package git

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"

	"github.com/umayr/brine/internal/durable"
)

// isolated are the settings of a repository that only Brine writes. Names are
// kept as they are, since nothing is ever checked out, and what Git has written
// is on the disk before a command ends.
var isolated = []string{
	"-c", "core.hooksPath=/dev/null", "-c", "core.attributesFile=/dev/null",
	"-c", "core.ignoreCase=false", "-c", "core.protectHFS=false", "-c", "core.protectNTFS=false",
	"-c", "core.fsync=" + durable.GitFsync(), "-c", "fastimport.unpackLimit=0",
}

// Isolated runs a Git command in the bare repository at gitDir and returns what
// it prints. Unlike every other command here it takes nothing from outside: no
// environment, no configuration or attributes of the user or the system, no
// hooks. It inherits held, so that a lock on that file lasts until the command
// has ended, also when Brine ends first.
func (r *Runner) Isolated(ctx context.Context, gitDir string, held *os.File, in io.Reader, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, r.Binary, append(append([]string{"--git-dir=" + gitDir}, isolated...), args...)...)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_DEFAULT_HASH=sha1", "GIT_DEFAULT_REF_FORMAT=files",
	}
	if held != nil {
		cmd.ExtraFiles = []*os.File{held}
	}
	var out, words bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &out, &words
	ownGroup(cmd)
	if err := runCmd(ctx, cmd); err != nil {
		msg := strings.TrimSpace(words.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, commandFailure(args[0], msg)
	}
	return out.Bytes(), nil
}
