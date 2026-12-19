package legacybroker

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/secretbroker"
)

// ErrUnavailable means the retired broker's state exists but cannot be read.
// Nothing is inferred from it: the server does not start.
var ErrUnavailable = errors.New("retired secret broker state unavailable; inspect protected state")

// StatePath is the fixed location of the broker's registrations.
func StatePath(data string) string { return filepath.Join(data, "broker-state", "references.db") }

// State is the retired broker's protected state, opened for reading. Brine
// never writes it. A stack stays protected while any of its registrations is
// not recorded as migrated.
type State struct {
	store   *secretbroker.Store
	records *Records
}

// OpenState opens the state under data. It returns nil, nil only when neither
// the state directory nor its permanent marker exists. Otherwise both must be
// readable, or the result is ErrUnavailable: removing a flag cannot lift the
// protection.
func OpenState(data string, records *Records) (*State, error) {
	return openState(data, records, secretbroker.Open)
}

// OpenStateReadOnly is OpenState for a tool that must not write beside a
// running Brine: nothing is recovered, rolled back or created.
func OpenStateReadOnly(data string, records *Records) (*State, error) {
	return openState(data, records, secretbroker.OpenReadOnly)
}

func openState(data string, records *Records, open func(string) (*secretbroker.Store, error)) (*State, error) {
	path := StatePath(data)
	_, err := os.Lstat(filepath.Dir(path))
	anchor, anchorErr := os.Lstat(filepath.Join(data, "broker-protected"))
	if os.IsNotExist(err) && os.IsNotExist(anchorErr) {
		return nil, nil
	}
	if err != nil || anchorErr != nil || !anchor.Mode().IsRegular() || anchor.Mode().Perm()&0077 != 0 {
		return nil, ErrUnavailable
	}
	store, err := open(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &State{store: store, records: records}, nil
}

// Close releases the state.
func (s *State) Close() {
	if s != nil {
		_ = s.store.Close()
	}
}

// Scopes lists the broker registrations of a stack.
func (s *State) Scopes(stack string) ([]secretbroker.Scope, error) {
	return s.store.ScopesForStack(stack)
}

// Load reads the latest saved references of a registration.
func (s *State) Load(scope secretbroker.Scope) (secretbroker.Snapshot, error) {
	return s.store.Load(scope)
}

// BackupTo writes a consistent copy of the state.
func (s *State) BackupTo(ctx context.Context, destination string) error {
	return s.store.BackupTo(ctx, destination)
}

// Protected is true while the broker registered the stack and not every
// registration is recorded as migrated. Any doubt keeps the protection.
//
// It reads only the stored state. The broker also protected stacks named by
// the policy's own registrations, but its startup wrote every such
// registration into this state first, so nothing the policy alone named is
// left unprotected here.
func (s *State) Protected(stack string) (bool, error) {
	if s == nil {
		return false, nil
	}
	protected, err := s.store.StackProtected(stack)
	if err != nil || !protected {
		return protected, err
	}
	scopes, err := s.store.ScopesForStack(stack)
	if err != nil || len(scopes) == 0 {
		return true, err
	}
	for _, scope := range scopes {
		if !s.records.Migrated(scope.RegistrationID) {
			return true, nil
		}
	}
	return false, nil
}

// WithUnprotected runs fn only when the stack is not protected by the retired
// broker. A protected stack, or state that cannot be read, never runs it.
func (s *State) WithUnprotected(ctx context.Context, stack string, fn func()) error {
	if ctx == nil || ctx.Err() != nil || s == nil || fn == nil {
		return ErrUnavailable
	}
	protected, err := s.Protected(stack)
	if err != nil || protected {
		return ErrUnavailable
	}
	fn()
	return nil
}

// RequireUnprotected is nil only for a stack the broker does not protect.
func (s *State) RequireUnprotected(stack string) error {
	protected, err := s.Protected(stack)
	if err != nil || protected {
		return ErrUnavailable
	}
	return nil
}
