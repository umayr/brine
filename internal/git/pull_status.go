package git

import (
	"context"
	"log"
	"time"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

// PullRunner is the Git functionality needed by a manual pull.
type PullRunner interface {
	CheckBranch(context.Context, string, string) error
	Pull(context.Context, string) (bool, error)
	ShortRef(context.Context, string) (string, error)
}

// PullStatusStore persists the latest manual pull observation.
type PullStatusStore interface {
	UpdateGitStatus(id store.StackID, commit, syncErr string, syncTime time.Time) error
	RecordChange(id store.StackID, by string) error
}

// SourceContext has a clone and a pull do what the stack's Git settings say. A
// connected repository's stack copies what the repository fetched.
func SourceContext(ctx context.Context, src *store.GitSource) context.Context {
	if src.Submodules && src.Repository == "" {
		return WithSubmodules(ctx, src.Folder)
	}
	return ctx
}

// PullAndRecord runs a manual pull and records its outcome on a best-effort
// basis. The pull may already have changed the working tree, so a later status
// or short-ref failure must not be reported as a failed pull or invite a retry.
func PullAndRecord(ctx context.Context, runner PullRunner, status PullStatusStore, id store.StackID, repoDir string, src *store.GitSource) (changed bool, commit string, err error) {
	if err = runner.CheckBranch(ctx, repoDir, src.Branch); err == nil {
		changed, err = runner.Pull(SourceContext(ctx, src), repoDir)
	}
	if err != nil {
		_ = status.UpdateGitStatus(id, "", err.Error(), time.Now())
		return false, "", err
	}
	if changed {
		// Whoever wrote the commits is not known: the person who pulled them is
		// recorded, and a pull by Brine adds and removes nobody.
		if err := status.RecordChange(id, auth.By(ctx)); err != nil {
			log.Print("Who last changed a stack's files could not be saved after a pull")
		}
	}
	commit, _ = runner.ShortRef(ctx, repoDir)
	_ = status.UpdateGitStatus(id, commit, "", time.Now())
	return changed, commit, nil
}
