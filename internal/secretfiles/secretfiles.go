// Package secretfiles keeps Brine's managed secret-file bindings and writes
// their values to targets through Dill (contract dill.secrets/1). Values
// pass through memory only: they are never stored, logged or returned.
package secretfiles

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

const (
	Contract       = "dill.secrets/1"
	DefaultDir     = "/var/lib/dill/secrets"
	LocalTarget    = "local"
	maxStackSecret = 256
)

// RemoteTarget names a paired host in the store's per-target records.
func RemoteTarget(host string) string { return "remote:" + host }

var identifier = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// ValidName reports whether s is usable as a secret-file stack or secret name.
func ValidName(s string) bool { return identifier.MatchString(s) }

// Requirement is what Dill says one declared secret file must look like.
type Requirement struct {
	Name string `json:"name"`
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	Mode string `json:"mode"`
}

// Status is the host's report for one declared secret file. Status is empty
// when the host did not say.
type Status struct {
	Requirement
	Status string `json:"status"`
}

// Writer writes, checks and removes files on one target.
type Writer interface {
	Write(ctx context.Context, stack string, r Requirement, value []byte) error
	// Status is what the target says of the file, as Dill words it, and
	// whether Dill wrote it.
	Status(ctx context.Context, stack string, r Requirement) (status string, managed bool, err error)
	Remove(ctx context.Context, stack, name string) error
}

var (
	// ErrExternal means the file at the path was not written by Dill's writer.
	ErrExternal    = errors.New("an external file already exists at this path")
	ErrInvalid     = errors.New("Dill refused the request")
	ErrUnavailable = errors.New("the secret writer is unavailable")
	// ErrBusy means another operation of the stack holds its files.
	ErrBusy = errors.New("the stack is busy on the host")
	// ErrRetype matches an Error that only setting the value again cures.
	ErrRetype = errors.New("set it again")
	// ErrConflictingGrants matches an Error of Conflicting.
	ErrConflictingGrants = errors.New("Give every grant the same uid, gid and mode")
)

// Error is safe to show: a secret name and a fixed reason, never a value.
type Error struct{ Name, Reason string }

// Is matches ErrRetype and ErrConflictingGrants.
func (e *Error) Is(target error) bool {
	return (target == ErrRetype || target == ErrConflictingGrants) && strings.HasSuffix(e.Reason, target.Error())
}

// Conflicting is the error of a secret whose grants differ in ownership or mode.
func Conflicting(name string) *Error {
	return &Error{Reason: fmt.Sprintf("Secret %q is granted with different uid, gid or mode. %s", name, ErrConflictingGrants)}
}

func (e *Error) Error() string {
	if e.Name == "" {
		return "Secrets unavailable: " + e.Reason + ". No operation was started."
	}
	return "Secrets unavailable: " + e.Name + " (" + e.Reason + "). No operation was started."
}

const (
	reasonStore         = "binding store unavailable"
	reasonRequirements  = "secret requirements unavailable; check the source and its grants, and that Dill supports " + Contract
	reasonNoProviders   = "secret providers not configured"
	ReasonUnsupported   = "target does not support managed secrets"
	ReasonNoRecord      = "no successful deploy to this target is recorded; deploy the stack first"
	ReasonReviewChanged = "bindings changed since the review; review again"
)

// Providers acquires values from operator-configured connections.
type Providers interface {
	// ManagedConnections lists the connections a binding may use.
	ManagedConnections() []secretproviders.Connection
	// View returns one fixed set of connections for a batch. A batch acquires
	// everything through it, so a change in the middle never mixes two sets.
	View() secretproviders.View
}

// Manager applies managed bindings before operations.
type Manager struct {
	Store *Store
	// providers are the configured connections, swapped atomically so a change
	// takes effect at once and an acquisition never mixes two sets.
	providers atomic.Pointer[providerSet]
}

type providerSet struct{ set Providers }

func NewManager(store *Store) *Manager { return &Manager{Store: store} }

// Providers returns the configured connections, or nil when none are.
func (m *Manager) Providers() Providers {
	if m == nil {
		return nil
	}
	p := m.providers.Load()
	if p == nil {
		return nil
	}
	return p.set
}

// Service returns the provider service, for the Settings page to add, change and
// remove saved connections, or nil when Brine has no providers.
func (m *Manager) Service() *secretproviders.Providers {
	if m == nil {
		return nil
	}
	p := m.providers.Load()
	if p == nil {
		return nil
	}
	sp, _ := p.set.(*secretproviders.Providers)
	return sp
}

// SetProviders swaps the connections. It is safe to call while acquisitions
// run: each finishes with the old set or the new, never a mix.
func (m *Manager) SetProviders(p Providers) {
	if p == nil {
		m.providers.Store(nil)
		return
	}
	m.providers.Store(&providerSet{p})
}

// HasWork reports whether an operation on target has files to write or remove.
func (m *Manager) HasWork(stack store.StackID, target string) (bool, error) {
	if m == nil {
		return false, nil
	}
	bindings, written, err := m.Store.work(stack, target)
	if err != nil {
		return false, &Error{Reason: reasonStore}
	}
	return len(bindings) > 0 || len(written) > 0, nil
}

// Prepare writes every provider binding of the stack, checks the files of its
// typed values, which it never writes, and removes managed files whose binding
// or typed value was removed. open and requirements are only called when there
// is something to do, so stacks without bindings never reach Dill. It returns
// the requirements it used, or nil when requirements were not needed. The
// caller holds the stack's operation lock.
func (m *Manager) Prepare(ctx context.Context, id store.StackID, stack, target string, open func(context.Context) (Writer, error), requirements func(context.Context) ([]Requirement, error)) ([]Requirement, error) {
	if work, err := m.HasWork(id, target); err != nil || !work {
		return nil, err
	}
	bindings, written, err := m.Store.work(id, target)
	if err != nil {
		return nil, &Error{Reason: reasonStore}
	}
	if !ValidName(stack) {
		return nil, &Error{Reason: "stack name is not valid for managed secrets"}
	}
	writer, err := open(ctx)
	if err != nil {
		if safe, ok := errors.AsType[*Error](err); ok {
			return nil, safe
		}
		return nil, &Error{Reason: ErrUnavailable.Error()}
	}
	var required []Requirement
	if len(bindings) > 0 {
		if required, err = requirements(ctx); err != nil {
			if safe, ok := errors.AsType[*Error](err); ok {
				return nil, safe
			}
			return nil, &Error{Reason: reasonRequirements}
		}
		if required, err = normalize(required); err != nil {
			return nil, err
		}
		if err = m.write(ctx, id, stack, target, writer, bindings, required); err != nil {
			return nil, err
		}
	}
	for _, name := range written {
		if _, bound := bindings[name]; bound {
			continue
		}
		if err := m.remove(ctx, id, stack, target, name, writer); err != nil {
			return nil, err
		}
	}
	return required, nil
}

// RemoveWritten removes every file Brine wrote for the stack on target, bound
// or not. The caller holds the stack's operation lock.
func (m *Manager) RemoveWritten(ctx context.Context, id store.StackID, stack, target string, writer Writer) error {
	written, err := m.Store.Written(id, target)
	if err != nil {
		return &Error{Reason: reasonStore}
	}
	for _, name := range written {
		if err := m.remove(ctx, id, stack, target, name, writer); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) remove(ctx context.Context, id store.StackID, stack, target, name string, writer Writer) error {
	// A file Dill no longer considers managed is not Brine's to remove.
	if err := writer.Remove(ctx, stack, name); err != nil && !errors.Is(err, ErrExternal) {
		return &Error{name, "removal failed: " + writerReason(err)}
	}
	if err := m.Store.forget(id, target, name); err != nil {
		return &Error{name, reasonStore}
	}
	return nil
}

func (m *Manager) write(ctx context.Context, id store.StackID, stack, target string, writer Writer, bindings map[string]Binding, required []Requirement) error {
	// A binding no service is granted has no owner or mode to write with.
	var pending []Requirement
	for _, r := range required {
		if b, ok := bindings[r.Name]; ok && !b.Typed() {
			pending = append(pending, r)
		}
	}
	// The provider's values first: a rewrite after a reboot restores them even
	// where a typed one is gone.
	if len(pending) > 0 {
		if err := m.writeBound(ctx, id, stack, target, writer, bindings, pending); err != nil {
			return err
		}
	}
	for _, r := range required {
		if b, ok := bindings[r.Name]; ok && b.Typed() {
			if err := checkTyped(ctx, stack, target, writer, b, r); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *Manager) writeBound(ctx context.Context, id store.StackID, stack, target string, writer Writer, bindings map[string]Binding, pending []Requirement) error {
	providers := m.Providers()
	if providers == nil {
		return &Error{pending[0].Name, reasonNoProviders}
	}
	// One fixed view for the whole batch: a change in the middle of a batch must
	// not mix two sets, nor send a token to another address.
	view := providers.View()
	values := make([]secrets.Value, 0, len(pending))
	defer func() {
		for _, v := range values {
			v.Close()
		}
	}()
	// Acquire everything before writing anything.
	ctx = secrets.OneSignIn(ctx)
	for _, r := range pending {
		value, err := view.Acquire(ctx, bindings[r.Name].Selector())
		if err != nil {
			var safe secrets.Error
			if !errors.As(err, &safe) {
				safe = secrets.ErrUnavailable
			}
			return &Error{r.Name, safe.Error()}
		}
		values = append(values, value)
	}
	for i, r := range pending {
		data := values[i].Bytes()
		if len(data) == 0 {
			return &Error{r.Name, "empty value"}
		}
		// Recorded first, so an interrupted write is still cleaned up later.
		if err := m.Store.markWritten(id, stack, target, r.Name); err != nil {
			clear(data)
			return &Error{r.Name, reasonStore}
		}
		err := writer.Write(ctx, stack, r, data)
		clear(data)
		values[i].Close()
		if err != nil {
			// The file there is not one Brine wrote.
			if errors.Is(err, ErrExternal) && m.Store.forget(id, target, r.Name) != nil {
				return &Error{r.Name, reasonStore}
			}
			return &Error{r.Name, "write failed: " + writerReason(err)}
		}
	}
	return nil
}

// writerReason maps writer failures to fixed text; anything else is opaque.
func writerReason(err error) string {
	for _, known := range []error{ErrExternal, ErrInvalid} {
		if errors.Is(err, known) {
			return known.Error()
		}
	}
	return ErrUnavailable.Error()
}

// normalize validates Dill's requirements and returns them in name order.
func normalize(in []Requirement) ([]Requirement, error) {
	if len(in) > maxStackSecret {
		return nil, &Error{Reason: reasonRequirements}
	}
	out := append([]Requirement{}, in...)
	slices.SortFunc(out, func(a, b Requirement) int { return strings.Compare(a.Name, b.Name) })
	n := 0
	for _, r := range out {
		if !ValidName(r.Name) || (r.Mode != "0400" && r.Mode != "0440") {
			return nil, &Error{Reason: reasonRequirements}
		}
		if n > 0 && out[n-1].Name == r.Name {
			if out[n-1] != r {
				return nil, &Error{r.Name, "conflicting_grants"}
			}
			continue
		}
		out[n] = r
		n++
	}
	return out[:n], nil
}
