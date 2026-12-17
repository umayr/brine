package secretfiles

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/projectsnapshot"
)

// Local runs `dill secrets` on this host.
type Local struct {
	Runner *dill.Runner
	Dir    string
}

// Status is Dill's report for one declared secret on this host.
type Status struct {
	Requirement
	Path    string `json:"path"`
	Managed bool   `json:"managed"`
	Status  string `json:"status"`
}

type reply struct {
	Contract string   `json:"contract"`
	Status   string   `json:"status"`
	Error    string   `json:"error"`
	Secrets  []Status `json:"secrets"`
}

// run returns Dill's decoded reply. Dill's own diagnostics are discarded: only
// the fixed refusal codes of the contract are interpreted.
func (l Local) run(ctx context.Context, stdin []byte, variableStack string, args ...string) (reply, error) {
	var out reply
	raw, code, err := l.Runner.SecretFiles(ctx, stdin, variableStack, args...)
	decodeErr := json.Unmarshal(raw, &out)
	if err != nil {
		if code == 1 && decodeErr == nil && out.Contract == Contract {
			switch out.Error {
			case "external":
				return reply{}, ErrExternal
			case "invalid_request":
				return reply{}, ErrInvalid
			}
		}
		return reply{}, ErrUnavailable
	}
	if decodeErr != nil || out.Contract != Contract {
		return reply{}, ErrUnavailable
	}
	return out, nil
}

// Requirements evaluates the stack's workspace source with its variables.
func (l Local) Requirements(ctx context.Context, stack, pklPath string) ([]Requirement, error) {
	return l.requirements(ctx, stack, stack, pklPath)
}

func (l Local) requirements(ctx context.Context, stack, variableStack, pklPath string) ([]Requirement, error) {
	out, err := l.run(ctx, nil, variableStack, "secrets", "requirements", "-f", pklPath, "-p", stack)
	if err != nil {
		return nil, err
	}
	if out.Secrets == nil {
		return nil, ErrUnavailable
	}
	required := make([]Requirement, len(out.Secrets))
	for i, s := range out.Secrets {
		required[i] = s.Requirement
	}
	return normalize(required)
}

// SnapshotRequirements evaluates exactly the captured files sent to a remote
// target. Brine variables are not transferred, so none are applied here.
func (l Local) SnapshotRequirements(ctx context.Context, stack string, snap projectsnapshot.Snapshot) ([]Requirement, error) {
	dir, err := os.MkdirTemp("", "brine-secret-source-")
	if err != nil {
		return nil, ErrUnavailable
	}
	defer os.RemoveAll(dir)
	for _, f := range snap.Files {
		if !filepath.IsLocal(f.Path) {
			return nil, ErrUnavailable
		}
		path := filepath.Join(dir, f.Path)
		if os.MkdirAll(filepath.Dir(path), 0700) != nil || os.WriteFile(path, f.Content, 0600) != nil {
			return nil, ErrUnavailable
		}
	}
	if !filepath.IsLocal(snap.Entrypoint) {
		return nil, ErrUnavailable
	}
	return l.requirements(ctx, stack, "", filepath.Join(dir, snap.Entrypoint))
}

// Status reports the declared secrets and their files on this host.
func (l Local) Status(ctx context.Context, stack, pklPath string) ([]Status, error) {
	out, err := l.run(ctx, nil, stack, "secrets", "status", "-f", pklPath, "-p", stack, "--secrets-dir", l.Dir)
	if err != nil {
		return nil, err
	}
	if out.Secrets == nil {
		return nil, ErrUnavailable
	}
	return out.Secrets, nil
}

func (l Local) Write(ctx context.Context, stack string, r Requirement, value []byte) error {
	out, err := l.run(ctx, value, "", "secrets", "write", "-p", stack, "--name", r.Name,
		"--uid", strconv.FormatUint(uint64(r.UID), 10), "--gid", strconv.FormatUint(uint64(r.GID), 10), "--mode", r.Mode, "--secrets-dir", l.Dir)
	if err == nil && out.Status != "written" {
		err = ErrUnavailable
	}
	return err
}

func (l Local) Remove(ctx context.Context, stack, name string) error {
	out, err := l.run(ctx, nil, "", "secrets", "remove", "-p", stack, "--name", name, "--secrets-dir", l.Dir)
	if err == nil && out.Status != "removed" && out.Status != "absent" {
		err = ErrUnavailable
	}
	return err
}

// PrepareLocal writes a local stack's managed files before an operation.
func (m *Manager) PrepareLocal(ctx context.Context, l Local, stack, pklPath string) error {
	_, err := m.Prepare(ctx, stack, LocalTarget,
		func(context.Context) (Writer, error) { return l, nil },
		func(ctx context.Context) ([]Requirement, error) { return l.Requirements(ctx, stack, pklPath) })
	var safe *Error
	if err != nil && !errors.As(err, &safe) {
		return &Error{Reason: ErrUnavailable.Error()}
	}
	return err
}
