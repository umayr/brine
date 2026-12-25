package core

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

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
		err = storageAs(engine.ProbeService(ctx, name, only, stack, orchestrator.StartOptions{}), kind, name)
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
		if err := check(orchestrator.StorageOfSnapshot, name, selected[name].Snapshot.Workload()); err != nil {
			return err
		}
	}
	if len(failed.Failures) > 0 {
		return failed
	}
	return nil
}

// CheckStartStorage looks for the storage that what a start or restart starts
// must have, before anything is stopped or started. starting is the container
// of each of those services.
func CheckStartStorage(ctx context.Context, engine orchestrator.Engine, stack string, cfg *Config, starting map[string]string) error {
	failed := &orchestrator.StorageError{}
	seen := map[string]bool{}
	for _, service := range slices.Sorted(maps.Keys(starting)) {
		for _, name := range config.StorageServices(cfg, service) {
			if seen[name] {
				continue
			}
			seen[name] = true
			only, err := cfg.Services[name].ExpectedStorage()
			if err != nil {
				return err
			}
			if only == nil {
				continue
			}
			// The engine has the image of a container that is there, whatever
			// became of the tag.
			live, err := engine.InspectConfig(ctx, starting[service])
			if err != nil {
				return err
			}
			only.PinnedImage, only.Platform = live.ImageID, cfg.Services[service].Platform
			err = probeStorage(ctx, engine, name, only, stack)
			var storage *orchestrator.StorageError
			if errors.As(err, &storage) {
				failed.Failures = append(failed.Failures, storage.Failures...)
			} else if err != nil {
				return err
			}
		}
	}
	if len(failed.Failures) > 0 {
		return failed
	}
	return nil
}

// probeStorage is ProbeService of a workload that only mounts storage. Mounts
// that the engine refuses, such as of a folder on the storage that is missing,
// are a StorageError too.
func probeStorage(ctx context.Context, engine orchestrator.Engine, service string, only *config.Service, stack string) error {
	err := engine.ProbeService(ctx, service, only, stack, orchestrator.StartOptions{})
	var rejected *orchestrator.ProbeError
	if !errors.As(err, &rejected) || !strings.HasPrefix(rejected.Field, "mounts") {
		return err
	}
	mounts, invalid := only.NormalizedVolumes()
	if invalid != nil {
		return invalid
	}
	refused := &orchestrator.StorageError{}
	for _, m := range mounts {
		refused.Failures = append(refused.Failures, orchestrator.StorageFailure{Kind: orchestrator.StorageOfService, Workload: service, Type: m.Type, Source: m.EngineName(stack),
			State: orchestrator.StorageMissing, Detail: "cannot be mounted", Remedy: "mount the storage on the engine's host"})
	}
	return refused
}

// HeldStorage is storage that containers of a stack do not start without.
type HeldStorage struct {
	Type, Source string
	File         string
	Services     []string
	// State is empty when its marker file is there. Which ID it holds is not
	// looked at: only the recipe says what it should be, and a start checks.
	State string
}

// heldPrefix sets the containers that read a stack's storage apart from the
// probes of a deployment, which removes only its own.
const heldPrefix = "storage:"

// ReadHeldStorage looks for the marker files that the stack's containers have
// mounted, and names the services that the engine did not start for want of one.
// It creates a container that never starts for each storage, and removes it.
func ReadHeldStorage(ctx context.Context, engine orchestrator.Engine, stack string) (found []HeldStorage, waiting []string, err error) {
	// One that hung may have left its container behind. While that cannot be
	// removed, no other is made.
	if err := engine.RemoveProbes(ctx, heldPrefix+stack); err != nil {
		return nil, nil, err
	}
	names, err := engine.ListStack(ctx, stack)
	if err != nil {
		return nil, nil, err
	}
	images := map[int]string{}
	for _, container := range slices.Sorted(slices.Values(names)) {
		live, err := engine.InspectConfig(ctx, container)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if orchestrator.HeldBack(live) {
			waiting = append(waiting, live.SystemLabels["dill.service"])
		}
		for _, h := range live.Holds {
			i := slices.IndexFunc(found, func(s HeldStorage) bool {
				return s.Type == h.Type && s.Source == h.Source && s.File == h.Expect.File
			})
			if i < 0 {
				i = len(found)
				found = append(found, HeldStorage{Type: h.Type, Source: h.Source, File: h.Expect.File})
				images[i] = live.ImageID
			}
			found[i].Services = append(found[i].Services, live.SystemLabels["dill.service"])
		}
	}
	for i := range found {
		probe, err := config.StorageProbe(found[i].Type, found[i].Source, found[i].File, images[i])
		if err != nil {
			return nil, nil, err
		}
		err = probeStorage(ctx, engine, "storage", probe, heldPrefix+stack)
		var storage *orchestrator.StorageError
		switch {
		case ctx.Err() != nil:
			return nil, nil, ctx.Err()
		case errors.As(err, &storage):
			if state := storage.Failures[0].State; state != orchestrator.StorageOther {
				found[i].State = state
			}
		case err != nil:
			found[i].State = orchestrator.StorageUnreadable
		}
	}
	return found, waiting, nil
}
