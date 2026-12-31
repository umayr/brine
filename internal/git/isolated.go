package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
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
	var out bytes.Buffer
	if err := r.isolatedTo(ctx, gitDir, held, in, &out, nil, args[0], args); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// ErrProtocol is a protocol version that UploadPack is not asked to speak.
var ErrProtocol = errors.New("unknown Git protocol version")

// uploadPack is what a repository lets a client of UploadPack see: main, and
// nothing else. Only upload-pack looks at who owns the repository, which on a
// share can be anyone.
var uploadPack = []string{
	"-c", "safe.directory=*",
	"-c", "uploadpack.hideRefs=refs/", "-c", "uploadpack.hideRefs=!refs/heads/main",
}

// UploadPack is what a smart HTTP server runs for a fetch from the bare
// repository at gitDir, isolated as Isolated is. protocol is what the client's
// Git-Protocol header says: "", "version=1" or "version=2". With advertise it
// writes what the client is told first, and reads nothing; without, it answers
// the request in in. A command that writes to out without success is stopped.
func (r *Runner) UploadPack(ctx context.Context, gitDir string, held *os.File, protocol string, advertise bool, in io.Reader, out io.Writer) error {
	var env []string
	switch protocol {
	case "":
	case "version=1", "version=2":
		env = []string{"GIT_PROTOCOL=" + protocol}
	default:
		return ErrProtocol
	}
	args := append(slices.Clone(uploadPack), "upload-pack", "--stateless-rpc", "--strict")
	if advertise {
		args = append(args, "--advertise-refs")
	}
	return r.isolatedTo(ctx, gitDir, held, in, out, env, "upload-pack", append(args, gitDir))
}

func (r *Runner) isolatedTo(ctx context.Context, gitDir string, held *os.File, in io.Reader, out io.Writer, env []string, name string, args []string) error {
	cmd := exec.CommandContext(ctx, r.Binary, append(append([]string{"--git-dir=" + gitDir}, isolated...), args...)...)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"), "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_NO_REPLACE_OBJECTS=1",
		"GIT_DEFAULT_HASH=sha1", "GIT_DEFAULT_REF_FORMAT=files",
	}, env...)
	if held != nil {
		cmd.ExtraFiles = []*os.File{held}
	}
	var words bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, out, &words
	ownGroup(cmd)
	if err := runCmd(ctx, cmd); err != nil {
		msg := strings.TrimSpace(words.String())
		if msg == "" {
			msg = err.Error()
		}
		return commandFailure(name, msg)
	}
	return nil
}
