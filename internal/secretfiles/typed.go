package secretfiles

import (
	"context"
	"errors"
	"slices"

	"github.com/umayr/brine/internal/store"
)

// A typed value goes from the owner to the target's file and nowhere else.
// Brine keeps that it was typed, by whom, when and for which target, never the
// value, its length or a digest, so it cannot write the file again.

var (
	// ErrUnknown means the target may or may not have written the value.
	ErrUnknown = errors.New("not known whether the value was written")
	// ErrUnrecorded means the value was written and Brine could not save that.
	ErrUnrecorded = errors.New("the value was written, but Brine could not record it")
)

const (
	reasonNotGranted  = "no service in the current source is granted it"
	statusPresent     = "present"
	reasonUnconfirmed = "not known whether it was written; set it again"
	reasonElsewhere   = "it was typed for another host; set it again"
)

// checkTyped refuses an operation whose typed file is not as it was left.
func checkTyped(ctx context.Context, stack, target string, writer Writer, b Binding, r Requirement) error {
	if b.Target != target {
		return &Error{r.Name, reasonElsewhere}
	}
	if !b.Confirmed {
		return &Error{r.Name, reasonUnconfirmed}
	}
	status, managed, err := writer.Status(ctx, stack, r)
	switch {
	case err != nil || status == "" || status == "unavailable":
		return &Error{r.Name, "file status unknown"}
	case status != statusPresent:
		return &Error{r.Name, "file " + status + "; set it again"}
	case !managed:
		return &Error{r.Name, ErrExternal.Error()}
	}
	return nil
}

// Type writes a value the owner typed for one secret the stack is granted,
// which replaces a provider binding of the name. revision is the one the owner
// saw. ErrUnknown and ErrUnrecorded say that the file may have changed; after
// any other error nothing was written. The caller holds the stack's operation
// lock.
func (m *Manager) Type(ctx context.Context, id store.StackID, stack, target, name string, revision int64, actor string, required []Requirement, writer Writer, value []byte, allowed func() error) error {
	if !ValidName(stack) || !ValidName(name) || len(value) == 0 || len(value) > MaxValue {
		return ErrInvalid
	}
	required, err := normalize(required)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(required, func(r Requirement) bool { return r.Name == name })
	if i < 0 {
		return &Error{name, reasonNotGranted}
	}
	r := required[i]
	snapshot, err := m.Store.Load(id)
	if err != nil {
		return &Error{name, reasonStore}
	}
	if snapshot.Revision != revision {
		return ErrRevision
	}
	status, managed, err := writer.Status(ctx, stack, r)
	if err != nil {
		return &Error{name, "the host did not say what is at that path"}
	}
	if status == statusPresent && !managed {
		return ErrExternal
	}
	// Asked here, after the waits for the host and right before the first record.
	if allowed != nil {
		if err := allowed(); err != nil {
			return err
		}
	}
	written, err := m.Store.Written(id, target)
	if err != nil || m.Store.markWritten(id, stack, target, name) != nil {
		return &Error{name, reasonStore}
	}
	// Recorded as unconfirmed first, so that a write with no answer leaves no
	// binding to overwrite it and nothing that lets an operation run on it.
	entry := Binding{Kind: KindTyped, Target: target}
	previous, revision, err := m.Store.replace(id, name, revision, actor, &entry)
	if errors.Is(err, ErrRevision) {
		return ErrRevision
	}
	if err != nil {
		return &Error{name, reasonStore}
	}
	err = writer.Write(ctx, stack, r, value)
	switch {
	case err == nil:
		entry.Confirmed = true
		if _, _, err := m.Store.replace(id, name, revision, actor, &entry); err != nil {
			return ErrUnrecorded
		}
		return nil
	case errors.Is(err, ErrExternal), errors.Is(err, ErrInvalid), errors.Is(err, ErrBusy):
		// The target refused before it wrote: the name keeps its earlier owner.
		if m.Store.restore(id, name, revision, previous) != nil {
			return &Error{name, reasonStore}
		}
		if !slices.Contains(written, name) && m.Store.forget(id, target, name) != nil {
			return &Error{name, reasonStore}
		}
		return err
	}
	return ErrUnknown
}
