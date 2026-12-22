package agentcmd

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

const preparedExecutableLimit = 256 << 20

func checkPreparedStartup(path string, grants httpsDeployGrants, native, applyReady bool, peers ...string) (bool, error) {
	granted := grants["candidate-prepare"] || grants["candidate-apply"]
	if path == "" && !granted {
		return false, nil
	}
	if path == "" || !granted || !native || !applyReady {
		return false, errors.New("prepared updates require combined Linux Dill, managed HTTPS, an existing private candidate store and explicit candidate grants")
	}
	if !separateDeploymentHistory(path, peers...) {
		return false, errors.New("prepared candidate store must be separate from other agent state")
	}
	root, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false, errors.New("prepared candidate store unavailable")
	}
	for _, peer := range peers {
		if peer == "" {
			continue
		}
		other, err := filepath.EvalSymlinks(peer)
		if err != nil || other == root || strings.HasPrefix(root, other+string(os.PathSeparator)) || strings.HasPrefix(other, root+string(os.PathSeparator)) || other == string(os.PathSeparator) {
			return false, errors.New("prepared candidate store must be separate from other agent state")
		}
	}
	return true, nil
}

// Fingerprint explicit operator-managed executable bytes. This never launches
// either tool. The trusted host must protect tool and ancestor paths during use.
func preparedExecutableDigest(path string) (string, error) {
	fail := errors.New("prepared toolchain unavailable or changed")
	if !filepath.IsAbs(path) {
		return "", fail
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", fail
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Mode().Perm()&0111 == 0 || before.Size() <= 0 || before.Size() > preparedExecutableLimit {
		return "", fail
	}
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(f, preparedExecutableLimit+1))
	after, statErr := os.Stat(path)
	if err != nil || statErr != nil || n != before.Size() || !os.SameFile(before, after) || after.Size() != n || !before.ModTime().Equal(after.ModTime()) {
		return "", fail
	}
	return "sha256:" + hex.EncodeToString(digest.Sum(nil)), nil
}

func openPreparedAgent(path, exe, pkl, socket, daemon, state, engineID string, generation uint64, grants httpsDeployGrants, execute PreparedExecutor, envs *stackEnvs) (*preparedApplier, error) {
	if execute == nil {
		return nil, prepared.ErrEvidence
	}
	identity, err := coordination.DockerIdentity(daemon)
	if err != nil {
		return nil, err
	}
	binary, err := preparedExecutableDigest(exe)
	if err != nil {
		return nil, err
	}
	pklDigest, err := preparedExecutableDigest(pkl)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(grants))
	for name, enabled := range grants {
		if enabled {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	target := preflight.Target{Engine: "docker", EndpointDigest: operation.Digest(socket), QualifiedIdentityDigest: "sha256:" + identity}
	policy := preparedPolicy{target: target, toolchain: operation.Digest("dill.prepared-toolchain/1\x00" + binary + "\x00" + pklDigest),
		policy: operation.Digest("dill.prepared-policy/1\x00" + target.EndpointDigest + "\x00" + target.QualifiedIdentityDigest + "\x00" + engineID + "\x00" + strconv.FormatUint(generation, 10) + "\x00" + strings.Join(names, "\x00"))}
	store, err := prepared.OpenStore(path)
	if err != nil {
		return nil, err
	}
	return &preparedApplier{store: store, socket: socket, daemon: daemon, stateDir: state, execute: execute, capture: cliPreparedCapture(exe, pkl, socket, daemon, state, envs),
		current: func() (preparedPolicy, error) {
			if current, err := preparedExecutableDigest(pkl); err != nil || current != pklDigest {
				return preparedPolicy{}, errors.New("prepared toolchain unavailable or changed")
			}
			return policy, nil
		}}, nil
}
