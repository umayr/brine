package core

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// storageAs names the workload of a StorageError as its caller knows it. The
// engine only sees a service.
func storageAs(err error, kind, name string) error {
	var storage *orchestrator.StorageError
	if errors.As(err, &storage) {
		for i := range storage.Failures {
			storage.Failures[i].Kind, storage.Failures[i].Workload = kind, name
		}
	}
	return err
}

// checkStorage looks for the storage markers of everything a deployment creates,
// and reports all that fail. The probes look again; this pass is for a caller
// that changes something, such as files, before they run. It needs the images.
func checkStorage(ctx context.Context, engine orchestrator.Engine, stack string, selected map[string]*config.Service, actions map[string]dag.Action, jobs *jobRun, hookJobs, snapshots []string) error {
	failed := &orchestrator.StorageError{}
	check := func(kind, name string, workload *config.Service) error {
		only, err := workload.ExpectedStorage()
		if err != nil || only == nil {
			return err
		}
		err = storageAs(engine.ProbeService(ctx, name, only, stack), kind, name)
		var storage *orchestrator.StorageError
		if errors.As(err, &storage) {
			failed.Failures = append(failed.Failures, storage.Failures...)
			return nil
		}
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(actions)) {
		if a := actions[name]; a == dag.ActionCreate || a == dag.ActionRecreate {
			if err := check(orchestrator.StorageOfService, name, selected[name]); err != nil {
				return err
			}
		}
	}
	if err := jobs.mounting(hookJobs, func(name string, j *config.Job) error {
		return check(orchestrator.StorageOfJob, name, j.Workload())
	}); err != nil {
		return err
	}
	for _, name := range snapshots {
		if s := selected[name].Snapshot; s.Host == "" {
			if err := check(orchestrator.StorageOfSnapshot, name, s.Workload()); err != nil {
				return err
			}
		}
	}
	if len(failed.Failures) > 0 {
		return failed
	}
	return nil
}
