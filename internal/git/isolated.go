package git

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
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

// IsolatedTo is Isolated that writes what is printed to out. A command that
// writes to out without success is stopped once ctx ends.
func (r *Runner) IsolatedTo(ctx context.Context, gitDir string, held *os.File, out io.Writer, args ...string) error {
	return r.isolatedTo(ctx, gitDir, held, nil, out, nil, args[0], args)
}

// ErrProtocol is a protocol version that Git is not asked to speak.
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
	env, err := protocolEnv(protocol)
	if err != nil {
		return err
	}
	args := append(slices.Clone(uploadPack), "upload-pack", "--stateless-rpc", "--strict")
	if advertise {
		args = append(args, "--advertise-refs")
	}
	return r.isolatedTo(ctx, gitDir, held, in, out, env, "upload-pack", append(args, gitDir))
}

// ReceivePack is UploadPack for a push: what a client is told first, or the
// taking of the request in in, with Git's answer written to out. A push is only
// ever taken into a repository that was made for it, so the client decides
// nothing about another. main is all it can change, and not delete or force.
// limit bounds the pack it may send.
func (r *Runner) ReceivePack(ctx context.Context, gitDir string, held *os.File, protocol string, advertise bool, limit int64, in io.Reader, out io.Writer) error {
	env, err := protocolEnv(protocol)
	if err != nil {
		return err
	}
	if !advertise {
		// What a client sends is small, and can unpack to gigabytes. Git and what it
		// starts to unpack are refused a larger piece of memory than this.
		env = append(env, "GIT_ALLOC_LIMIT=32m")
	}
	args := []string{
		"-c", "safe.directory=*",
		"-c", "receive.hideRefs=refs/", "-c", "receive.hideRefs=!refs/heads/main",
		"-c", "receive.denyDeletes=true", "-c", "receive.denyNonFastForwards=true",
		"-c", "receive.fsckObjects=true", "-c", "transfer.fsckObjects=true",
		"-c", "receive.maxInputSize=" + strconv.FormatInt(limit, 10),
		"-c", "receive.advertisePushOptions=true", "-c", "receive.autogc=false",
		"-c", "core.bigFileThreshold=8m",
		"-c", "core.deltaBaseCacheLimit=8m", "-c", "pack.threads=1",
		"receive-pack", "--stateless-rpc",
	}
	if advertise {
		args = append(args, "--advertise-refs")
	}
	return r.isolatedTo(ctx, gitDir, held, in, out, env, "receive-pack", append(args, gitDir))
}

// OverMemory is whether Git, by its answer to the client or the error of its
// run, stopped at the limit of ReceivePack's memory.
func OverMemory(answer []byte, err error) bool {
	const said = "attempting to allocate"
	return bytes.Contains(answer, []byte(said)) || err != nil && strings.Contains(err.Error(), said)
}

// protocolEnv is what tells Git the protocol version a client speaks.
func protocolEnv(protocol string) ([]string, error) {
	switch protocol {
	case "":
		return nil, nil
	case "version=1", "version=2":
		return []string{"GIT_PROTOCOL=" + protocol}, nil
	}
	return nil, ErrProtocol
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
