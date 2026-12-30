package host

import (
	"context"
	"errors"
	"fmt"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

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
	SecretUnavailable       SecretFileStatus = "unavailable" // could not be checked
)

// SecretState is one secret file.
type SecretState struct {
	SecretGrant
	Managed bool // written by Dill
	Status  SecretFileStatus
}

// WriteSecret creates or replaces a managed file from a value of 1 to 65536
// bytes. It never overwrites a file Dill did not write. Unlike the command, it
// takes the stack's secrets lock, which a running Apply holds, so a file cannot
// change under it. It does not wait: a held lock is [ReasonStackBusy] and
// nothing changes. It is one lock per stack in this state folder, whichever
// engine mounts the files.
func (h *Host) WriteSecret(ctx context.Context, stack string, grant SecretGrant, value []byte) error {
	release, err := h.lockSecrets(ctx, stack, grant.Name)
	if err != nil {
		return err
	}
	defer release()
	return secretError(h.secrets.Write(stack, grant.Name, fileGrant(grant), value))
}

// RemoveSecret removes a managed file and reports whether there was one. It
// takes the stack's secrets lock, as [Host.WriteSecret] does.
func (h *Host) RemoveSecret(ctx context.Context, stack, name string) (removed bool, err error) {
	release, err := h.lockSecrets(ctx, stack, name)
	if err != nil {
		return false, err
	}
	defer release()
	removed, err = h.secrets.Remove(stack, name)
	return removed, secretError(err)
}

// SecretRequirements lists the files the services of a recipe need, sorted by
// name. It takes no lock. A recipe whose services are granted no secret needs
// none, whatever the stack is called. Otherwise it refuses a stack name that
// cannot have secret files and a recipe that names another stack, with
// [ReasonInvalidRequest], and one secret granted with different ownership or
// mode, with [ReasonInvalidConfig] and that secret in Secrets as
// [SecretConflictingGrants] (dill secrets says invalid_request).
func (h *Host) SecretRequirements(ctx context.Context, stack string, recipe Recipe) ([]SecretGrant, error) {
	evaluator, path, err := prepare(h.pkl, recipe)
	if err != nil {
		return nil, err
	}
	cfg, err := evaluator.Load(ctx, path)
	if err != nil {
		found, err := invalidity(ctx, err, recipe, evaluator)
		if err != nil {
			return nil, err
		}
		return nil, &Error{Reason: found.Reason, Detail: found.Detail, Diagnostics: found.Diagnostics}
	}
	grants, err := secretGrants(cfg)
	// A stack without secrets has no files, whatever it is called.
	if err == nil && len(grants) == 0 {
		return grants, nil
	}
	if _, err := h.secrets.Path(stack, "a"); err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: "a stack with secrets is named with a lowercase letter followed by up to 62 lowercase letters, digits or '-'"}
	}
	if cfg.Name != "" && cfg.Name != stack {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: otherName(cfg.Name, stack, recipe.Variables)}
	}
	return grants, err
}

// otherName says that a recipe with secrets is not of the stack it is sent for,
// whose secret files it would take under the wrong name. A name that comes from
// a variable is not shown.
func otherName(recipe, stack string, variables map[string]string) string {
	return detail(fmt.Sprintf("the recipe's name is %q but the stack is named %q; with secrets the two must be the same", recipe, stack),
		config.KnownValues(variables, nil, stack))
}

// secretGrants are the files a configuration's services need, sorted by name.
func secretGrants(cfg *config.DillConfig) ([]SecretGrant, error) {
	grants := []SecretGrant{}
	for _, need := range secretfiles.Requirements(cfg) {
		if need.Conflict {
			return nil, &Error{Reason: ReasonInvalidConfig, Detail: "secret " + need.Name + " is granted with different ownership or mode",
				Secrets: []SecretState{{SecretGrant: SecretGrant{Name: need.Name}, Status: SecretConflictingGrants}}}
		}
		grants = append(grants, SecretGrant{Name: need.Name, UID: need.Grant.UID, GID: need.Grant.GID, Mode: uint32(need.Grant.Mode)})
	}
	return grants, nil
}

// SecretStatus checks the file of each grant, in order. It evaluates nothing,
// so it also serves a stack whose recipe is gone. No grants is no files,
// whatever the stack is called. Names must be unique. A file
// that cannot be checked has [SecretUnavailable]; the others are still
// reported.
func (h *Host) SecretStatus(ctx context.Context, stack string, grants []SecretGrant) ([]SecretState, error) {
	invalid := &Error{Reason: ReasonInvalidRequest}
	if len(grants) == 0 {
		return []SecretState{}, nil
	}
	// A name that is valid with any stack is valid; this checks the stack.
	if _, err := h.secrets.Path(stack, "a"); err != nil {
		return nil, invalid
	}
	states := make([]SecretState, 0, len(grants))
	seen := map[string]bool{}
	for _, grant := range grants {
		if err := ctx.Err(); err != nil {
			return nil, contextError(ctx)
		}
		if seen[grant.Name] {
			return nil, invalid
		}
		seen[grant.Name] = true
		state := SecretState{SecretGrant: grant, Status: SecretPresent}
		managed, err := h.secrets.Inspect(stack, grant.Name, fileGrant(grant))
		if err != nil {
			var reason secretfiles.Error
			if !errors.As(err, &reason) {
				reason = secretfiles.Unavailable
			}
			if reason == secretfiles.InvalidRequest {
				return nil, invalid
			}
			state.Status = SecretFileStatus(reason)
		}
		state.Managed = managed
		states = append(states, state)
	}
	return states, nil
}

// lockSecrets checks the names before anything is locked or created.
func (h *Host) lockSecrets(ctx context.Context, stack, name string) (func(), error) {
	if ctx.Err() != nil {
		return nil, contextError(ctx)
	}
	if _, err := h.secrets.Path(stack, name); err != nil {
		return nil, &Error{Reason: ReasonInvalidRequest}
	}
	release, err := h.state.LockSecrets(stack)
	if err != nil {
		return nil, journalError(err)
	}
	return release, nil
}

func fileGrant(grant SecretGrant) secretfiles.Grant {
	return secretfiles.Grant{UID: grant.UID, GID: grant.GID, Mode: int64(grant.Mode)}
}

// secretError turns a refusal to write, remove or read a file into an Error.
func secretError(err error) error {
	var reason secretfiles.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &reason) && reason == secretfiles.External:
		return &Error{Reason: ReasonSecretFileExternal}
	case errors.As(err, &reason) && reason == secretfiles.InvalidRequest:
		return &Error{Reason: ReasonInvalidRequest}
	}
	return &Error{Reason: ReasonSecretFileUnavailable}
}
