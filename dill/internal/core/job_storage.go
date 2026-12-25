package core

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// jobStorage is what a job's container mounts: its volumes, and the files of
// its grants that an entry point authorized on ctx.
func jobStorage(ctx context.Context, name string, j *config.Job) ([]config.VolumeMount, []config.ResolvedSecret, error) {
	mounts, err := j.Workload().NormalizedVolumes()
	if err != nil || len(j.Secrets) == 0 {
		return mounts, nil, err
	}
	files, ok := config.SecretFilesFrom(ctx)
	if !ok || files.Unread || len(files.JobMounts[name]) != len(j.Secrets) {
		return nil, nil, config.ErrSecretUnavailable
	}
	return mounts, files.JobMounts[name], nil
}

// pullsJob reports whether a job's image is pulled before it runs. A pinned one
// never is.
func pullsJob(j *config.Job, exists bool) bool {
	return j.PinnedImage == "" && (j.PullPolicy == "always" || (!exists && j.PullPolicy != "never"))
}

// mounting visits the jobs that running names runs and that mount something.
// Jobs without mounts need no probe and are left alone.
func (r *jobRun) mounting(names []string, visit func(string, *config.Job) error) error {
	seen := map[string]bool{}
	var walk func(string) error
	walk = func(n string) error {
		j := r.cfg.Jobs[n]
		// A manual job is only checked, unless it is the one named.
		if seen[n] || j == nil || (j.Manual() && n != r.named) {
			return nil
		}
		seen[n] = true
		for _, d := range j.AfterJobs {
			if err := walk(d); err != nil {
				return err
			}
		}
		if !j.HasStorage() {
			return nil
		}
		return visit(n, j)
	}
	for _, n := range names {
		if err := walk(n); err != nil {
			return err
		}
	}
	return nil
}

// pullMounting pulls what probeMounting needs: a probe needs the image, as the
// run does.
func (r *jobRun) pullMounting(ctx context.Context, names []string) error {
	return r.mounting(names, func(n string, j *config.Job) error {
		exists, err := r.engine.ImageExists(ctx, j.ImageRef(), "")
		if err != nil {
			return err
		}
		if pullsJob(j, exists) {
			if err := dag.Pull(ctx, r.engine, j.Image, "", io.Discard); err != nil {
				return fmt.Errorf("pull job %q image failed", n)
			}
		}
		return nil
	})
}

// probeMounting has the engine try the container spec of each mounting job, so
// that one it rejects, such as for a missing bind source, fails before any
// change.
func (r *jobRun) probeMounting(ctx context.Context, names []string) error {
	return r.mounting(names, func(n string, j *config.Job) error {
		probeCtx := ctx
		if files, ok := config.SecretFilesFrom(ctx); ok {
			probeCtx = config.WithSecretFiles(ctx, files.ForJob(n))
		}
		err := r.engine.ProbeService(probeCtx, n, j.Workload(), r.stack, orchestrator.StartOptions{})
		var rejected *orchestrator.ProbeError
		if errors.As(err, &rejected) {
			rejected.Job = true
			return rejected
		}
		if errors.As(err, new(*orchestrator.StorageError)) {
			return storageAs(err, orchestrator.StorageOfJob, n)
		}
		if err != nil {
			return fmt.Errorf("job %q: %w", n, err)
		}
		return nil
	})
}

// probe is both, for running jobs outside a deployment.
func (r *jobRun) probe(ctx context.Context, names []string) error {
	if err := r.pullMounting(ctx, names); err != nil {
		return err
	}
	return r.probeMounting(ctx, names)
}
