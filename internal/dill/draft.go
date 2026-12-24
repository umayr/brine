package dill

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/dill/host"
)

// CheckDraft evaluates files nobody has accepted as the project of a stack,
// without the network, in a private folder that is gone when it returns. It is
// given the variables passed here and no others. A draft that is invalid is an
// answer; the error is for a check that could not run. One check of a draft
// runs at a time.
func (r *Runner) CheckDraft(ctx context.Context, stack, entrypoint string, files, variables map[string]string) (host.Validation, error) {
	if r == nil || r.InProcess == nil {
		return host.Validation{}, errNoHostPackage
	}
	select {
	case draftTurn <- struct{}{}:
		defer func() { <-draftTurn }()
	case <-ctx.Done():
		return host.Validation{}, ErrDraftBusy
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
	// Under the stack's own name, which Pkl and Dill may show.
	folder := filepath.Join(root, stack)
	if err := os.Mkdir(folder, 0o700); err != nil {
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
	result, err := r.evaluate(ctx, stack, host.Recipe{Root: folder, Entrypoint: entrypoint, Variables: variables}, nil, true)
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

// draftTurn is held by the one check of a draft that runs. The checks of what
// people type have turns of their own, so an agent never delays them.
var draftTurn = make(chan struct{}, 1)

// ErrDraftBusy is a check that had no turn in time.
var ErrDraftBusy = errors.New("another draft is being checked; try again")

var errDraftCopy = errors.New("the draft's files could not be copied for checking")
