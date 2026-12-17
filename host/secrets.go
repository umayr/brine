package host

import "context"

// Secret files have the semantics of the dill secrets command, contract
// dill.secrets/1: <SecretsDir>/<stack>/<name>, and a marker for each file Dill
// wrote. Stack and secret names are a lowercase letter followed by up to 62
// lowercase letters, digits or '-'. Failures are an [*Error].

// SecretGrant is the ownership and mode a secret file must have.
type SecretGrant struct {
	Name     string
	UID, GID int64
	Mode     uint32 // 0400 or 0440
}

// SecretFileStatus is "present", or why a file cannot be used.
type SecretFileStatus string

const (
	SecretPresent           SecretFileStatus = "present"
	SecretMissing           SecretFileStatus = "missing"
	SecretNotRegular        SecretFileStatus = "not_regular"
	SecretSymlink           SecretFileStatus = "symlink"
	SecretEmpty             SecretFileStatus = "empty"
	SecretTooLarge          SecretFileStatus = "too_large"
	SecretUnsafeMode        SecretFileStatus = "unsafe_mode"
	SecretOwnerMismatch     SecretFileStatus = "owner_mismatch"
	SecretModeMismatch      SecretFileStatus = "mode_mismatch"
	SecretUnreadable        SecretFileStatus = "unreadable"
	SecretConflictingGrants SecretFileStatus = "conflicting_grants"
	SecretUnsafeDirectory   SecretFileStatus = "unsafe_directory"
)

// SecretState is one secret file.
type SecretState struct {
	SecretGrant
	Managed bool // written by Dill
	Status  SecretFileStatus
}

// WriteSecret creates or replaces a managed file from a value of 1 to 65536
// bytes. It never overwrites a file Dill did not write. Unlike the command, it
// takes the stack's lock, so that a file cannot change under a running Apply.
func (h *Host) WriteSecret(ctx context.Context, stack string, grant SecretGrant, value []byte) error {
	return ErrNotImplemented
}

// RemoveSecret removes a managed file and reports whether there was one. It
// takes the stack's lock.
func (h *Host) RemoveSecret(ctx context.Context, stack, name string) (removed bool, err error) {
	return false, ErrNotImplemented
}

// SecretRequirements lists the files the services of a recipe need, sorted by
// name. It refuses one name granted with different ownership or mode.
func (h *Host) SecretRequirements(ctx context.Context, stack string, recipe Recipe) ([]SecretGrant, error) {
	return nil, ErrNotImplemented
}

// SecretStatus checks the file of each grant, in order. It evaluates nothing,
// so it also serves a stack whose recipe is gone. Names must be unique.
func (h *Host) SecretStatus(ctx context.Context, stack string, grants []SecretGrant) ([]SecretState, error) {
	return nil, ErrNotImplemented
}
