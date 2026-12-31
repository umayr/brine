package dill

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/store"
)

// CheckDraft evaluates files nobody has accepted as the project of a stack,
// with little memory, in a private folder that is gone
// when it returns. It is given the variables passed here and no others. A draft
// that is invalid is an answer; the error is for a check that could not run.
func (r *Runner) CheckDraft(ctx context.Context, stack, entrypoint string, files, variables map[string]string) (host.Validation, error) {
	if r == nil || r.InProcess == nil {
		return host.Validation{}, errNoHostPackage
	}
	temp, err := os.MkdirTemp("", "brine-draft-*")
	if err != nil {
		return host.Validation{}, errDraftCopy
	}
	defer os.RemoveAll(temp)
	root, err := filepath.EvalSymlinks(temp)
	if err != nil {
		return host.Validation{}, errDraftCopy
	}
	// Named as a host names the folder it deploys the stack from, since a recipe
	// can learn where it is.
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return host.Validation{}, errDraftCopy
	}
	folder := filepath.Join(root, "snapshots", stack, hex.EncodeToString(id[:]))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return host.Validation{}, errDraftCopy
	}
	in, err := os.OpenRoot(folder)
	if err != nil {
		return host.Validation{}, errDraftCopy
	}
	defer in.Close()
	for name, text := range files {
		if err := errors.Join(in.MkdirAll(path.Dir(name), 0o700), in.WriteFile(name, []byte(text), 0o600)); err != nil {
			return host.Validation{}, errDraftCopy
		}
	}
	options := *r.InProcess
	options.Stack, options.MemoryLimit = stack, host.DraftMemoryLimit
	result, err := host.Validate(ctx, options, host.Recipe{Root: folder, Entrypoint: entrypoint, Variables: variables}, nil)
	if err != nil {
		return result, inFolder(err, folder, stack)
	}
	hide := func(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, folder, stack), root, "") }
	result.Detail = hide(result.Detail)
	for i := range result.Diagnostics {
		result.Diagnostics[i].Message = hide(result.Diagnostics[i].Message)
	}
	return result, nil
}

// ValidateFiles checks files, all of a workspace stack's source, before they are
// saved, with the stack's variables. It answers as [Runner.Validate] does.
func (r *Runner) ValidateFiles(ctx context.Context, id store.StackID, stack, entrypoint string, files map[string]string) error {
	_, err := r.CheckFiles(ctx, id, stack, entrypoint, files)
	return err
}

// CheckFiles is [Runner.ValidateFiles] with what the check found.
func (r *Runner) CheckFiles(ctx context.Context, id store.StackID, stack, entrypoint string, files map[string]string) (host.Validation, error) {
	var variables map[string]string
	if r != nil && r.Variables != nil {
		var err error
		if variables, err = r.Variables.Effective(id); err != nil {
			return host.Validation{}, errors.New("configuration variables unavailable")
		}
	}
	result, err := r.CheckDraft(ctx, stack, entrypoint, files, variables)
	if err != nil {
		return result, err
	}
	_, err = answer(result, stack)
	return result, err
}

var errDraftCopy = errors.New("the draft's files could not be copied for checking")
