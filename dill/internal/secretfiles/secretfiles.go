// Package secretfiles implements dill.secrets/1: secrets that exist as
// files on the target. No error or result of this package carries a value.
package secretfiles

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
)

const (
	Contract = "dill.secrets/1"
	// DefaultRoot is on disk: the engine starts containers at boot by itself,
	// and one whose secret file is gone then stays stopped.
	DefaultRoot = "/var/lib/dill/secrets"
	RootEnv     = "DILL_SECRETS_DIR"
	MaxSize     = 65536
)

// Error is a fixed reason code.
type Error string

func (e Error) Error() string { return string(e) }

// Reasons a file does not satisfy its grant.
const (
	Missing           Error = "missing"
	NotRegular        Error = "not_regular"
	Symlink           Error = "symlink"
	Empty             Error = "empty"
	TooLarge          Error = "too_large"
	UnsafeMode        Error = "unsafe_mode"
	OwnerMismatch     Error = "owner_mismatch"
	ModeMismatch      Error = "mode_mismatch"
	Unreadable        Error = "unreadable"
	ConflictingGrants Error = "conflicting_grants"
	UnsafeDirectory   Error = "unsafe_directory"
)

// Reasons a write or remove is refused.
const (
	External       Error = "external"
	InvalidRequest Error = "invalid_request"
	Unavailable    Error = "unavailable"
)

var identifier = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Grant is the ownership and permission bits a secret file must have.
type Grant struct {
	UID, GID, Mode int64
}

func (g Grant) valid() bool {
	return g.UID >= 0 && g.UID <= 2147483647 && g.GID >= 0 && g.GID <= 2147483647 && (g.Mode == 0400 || g.Mode == 0440)
}

// Requirement is one granted secret. Conflict marks grants that give the
// name with different ownership or mode; Grant is then the first of them.
type Requirement struct {
	Name     string
	Grant    Grant
	Conflict bool
}

// Requirements lists the secrets that services and jobs of a validated
// configuration grant, sorted by name. A declared secret nothing grants needs no file.
func Requirements(cfg *config.DillConfig) []Requirement {
	workloads := cfg.StorageWorkloads()
	out := make([]Requirement, 0, len(cfg.Secrets))
	for _, declared := range cfg.Secrets {
		req := Requirement{Name: declared.Name}
		granted := false
		for _, w := range workloads {
			for _, g := range w.Workload.Secrets {
				if g.Name != declared.Name {
					continue
				}
				grant := Grant{UID: g.UID, GID: g.GID, Mode: g.Mode}
				if !granted {
					req.Grant, granted = grant, true
				} else if grant != req.Grant {
					req.Conflict = true
				}
			}
		}
		if granted {
			out = append(out, req)
		}
	}
	slices.SortFunc(out, func(a, b Requirement) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// Root is a secrets directory. It need not exist yet.
type Root struct{ path string }

// NewRoot accepts an absolute, clean path. Symlinked components are refused
// whenever the path is opened.
func NewRoot(path string) (Root, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(os.PathSeparator) || strings.ContainsRune(path, 0) {
		return Root{}, InvalidRequest
	}
	return Root{path}, nil
}

// Path is where the file of a secret lives.
func (r Root) Path(stack, name string) (string, error) {
	if !identifier.MatchString(stack) || !identifier.MatchString(name) {
		return "", InvalidRequest
	}
	return filepath.Join(r.path, stack, name), nil
}

// Revision identifies file content inside the aggregate config hash. It is a
// content digest: never print it.
func revision(data []byte) string {
	sum := sha256.Sum256(data)
	return "f" + hex.EncodeToString(sum[:])[:40]
}
