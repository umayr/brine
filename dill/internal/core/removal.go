package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/internal/dag"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// RemovalAction says how far a removal goes.
type RemovalAction string

const (
	RemovalStop     RemovalAction = "stop"     // stops the containers
	RemovalDown     RemovalAction = "down"     // stops and removes them, with the down hooks
	RemovalStopped  RemovalAction = "rm"       // removes those that do not run
	RemovalTeardown RemovalAction = "teardown" // down without hooks, then networks, volumes and images
)

// RemovalRequest asks for a removal.
type RemovalRequest struct {
	Action   RemovalAction
	Stack    string
	Config   *Config  // nil finds the stack by its labels
	Services []string // none is the whole stack
	// DeleteVolumes has a teardown delete the volumes that are the stack's own.
	// Snapshots says that stored snapshots are on record.
	DeleteVolumes, Snapshots bool
	// ForceImages removes the recipe's image tags even if other tags name the
	// image.
	ForceImages bool
}

// StackRemoval is what a stop, down, rm or teardown does to a stack, as it was
// reviewed. Everything in it is acted on by the ID it had then.
type StackRemoval struct {
	RemovalRequest
	Intent *orchestrator.RemovalIntent // dependents first
	States map[string]string           // of a stop or rm: container ID to state
	Jobs   []orchestrator.JobContainer // of a whole stack
	// Before and After are the jobs of a down's hooks.
	Before, After []string
	Owned         []orchestrator.Owned
	Volumes       []string                 // the stack's, which a teardown keeps
	Tags          []orchestrator.KeptImage // Dill's own, of the images it kept
	Images        []ImageRef
	// Settled has the IDs of containers that have what is asked already.
	Settled map[string]bool
	// Stopping, if set, runs the beforeStop jobs: after a down's first hooks
	// and before any container is stopped. Its error stops the removal.
	Stopping func(context.Context) error

	scope orchestrator.OwnedScope
	order *dag.RemovalOrder
}

// ImageRef is an image a teardown removes, as the engine has it now.
type ImageRef struct{ Name, ID string }

// RemovalSteps makes the changes of a removal and records them.
type RemovalSteps interface {
	// Container stops and removes a container, as far as c says.
	Container(ctx context.Context, c orchestrator.LeavingContainer) error
	// Change removes an image, network or volume with do, which says why if it
	// is kept.
	Change(ctx context.Context, kind, name string, do func(context.Context) (kept string, err error)) error
	// Hold notes what is left without a try.
	Hold(kind, name string, why error)
}

// errVolumeKept fails a teardown that did not delete a volume it reviewed for
// deletion.
var errVolumeKept = errors.New("a volume that was to be deleted is still there")

// movedTag is the error for an image whose tag was moved after the review.
type movedTag string

func (m movedTag) Error() string {
	return "the tag of " + string(m) + " no longer names the reviewed image; retained"
}
func (movedTag) Unwrap() error { return orchestrator.ErrOwnershipConflict }

// ReviewRemoval reads what a removal would act on and changes nothing. It fails
// if any of it cannot be read or is not the stack's own.
func ReviewRemoval(ctx context.Context, engine orchestrator.Engine, request RemovalRequest) (*StackRemoval, error) {
	r := &StackRemoval{RemovalRequest: request, States: map[string]string{}, Settled: map[string]bool{}}
	cfg, stack, whole := request.Config, request.Stack, len(request.Services) == 0
	if stack == "" {
		return nil, errors.New("a removal needs the name of a stack")
	}
	var targets []orchestrator.RemovalTarget
	for _, name := range request.Services {
		targets = append(targets, orchestrator.RemovalTarget{Name: cfg.Services[name].EffectiveContainerName(stack, name), Service: name})
	}
	if whole {
		names, err := engine.ListStack(ctx, stack)
		if err != nil {
			return nil, fmt.Errorf("listing stack %q: %w", stack, err)
		}
		for _, name := range names {
			targets = append(targets, orchestrator.RemovalTarget{Name: name})
		}
	}
	var err error
	if r.Intent, err = orchestrator.CaptureRemovalIntent(ctx, engine, stack, targets); err != nil {
		return nil, err
	}
	if r.order, err = dag.NewRemovalOrder(cfg, stack); err != nil {
		return nil, err
	}
	// Without a recipe's edges it stays with network consumers first.
	r.order.SortResources(r.Intent.Resources)
	if request.Action == RemovalStop || request.Action == RemovalStopped {
		for _, c := range r.Intent.Resources {
			status, err := engine.ServiceStatus(ctx, c.Name)
			if err != nil || status == nil {
				return nil, errors.Join(err, errors.New("no status of "+c.Name))
			}
			r.States[c.ID] = status.State
		}
	}
	if request.Action != RemovalStop {
		if err := r.shareNetworks(ctx, engine); err != nil {
			return nil, err
		}
	}
	if request.Action == RemovalDown {
		if r.Before, r.After, err = planDownHooks(ctx, engine, r.Intent, cfg); err != nil {
			return nil, err
		}
	}
	if request.Action != RemovalStop && whole {
		if r.Jobs, err = orchestrator.StackJobs(ctx, engine, stack); err != nil {
			return nil, err
		}
	}
	if request.Action != RemovalTeardown {
		return r, nil
	}
	r.scope = orchestrator.OwnedScope{Stack: stack, Recipe: cfg, Leaving: map[string]bool{}, Data: request.DeleteVolumes, Snapshots: request.Snapshots}
	for _, c := range r.Intent.Resources {
		r.scope.Leaving[c.ID] = true
	}
	for _, job := range r.Jobs {
		r.scope.Leaving[job.ID] = true
	}
	if r.Owned, err = orchestrator.ReviewOwned(ctx, engine, r.scope); err != nil {
		return nil, err
	}
	if !request.DeleteVolumes {
		if r.Volumes, err = engine.ListStackVolumes(ctx, stack); err != nil {
			return nil, fmt.Errorf("list volumes for stack %q: %w", stack, err)
		}
		slices.Sort(r.Volumes)
	}
	if r.Tags, err = orchestrator.KeptImages(ctx, engine, stack); err != nil {
		return nil, err
	}
	seen := map[string]bool{"": true}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		image := cfg.Services[name].Image
		if seen[image] {
			continue
		}
		seen[image] = true
		id, err := engine.LocalImageID(ctx, image, "")
		if err != nil {
			return nil, &orchestrator.ResourceError{Operation: "inspect image", Resource: image, Err: err}
		}
		if id != "" {
			r.Images = append(r.Images, ImageRef{Name: image, ID: id})
		}
	}
	return r, nil
}

// shareNetworks has each container that uses another's network go before it, as
// the engine has them now, whether or not the recipe names either. One that is
// not among the removal's containers stops it.
func (r *StackRemoval) shareNetworks(ctx context.Context, engine orchestrator.Engine) error {
	going := slices.DeleteFunc(slices.Clone(r.Intent.Resources), func(c orchestrator.OwnedResource) bool { return r.Leaves(r.States[c.ID]) })
	consumers, err := orchestrator.ConsumersOf(ctx, engine, going)
	if err != nil {
		return err
	}
	uses := map[string]string{}
	for _, c := range consumers {
		if !slices.ContainsFunc(r.Intent.Resources, func(o orchestrator.OwnedResource) bool { return o.ID == c.ID }) {
			owner := going[slices.IndexFunc(going, func(o orchestrator.OwnedResource) bool { return o.ID == c.Owner })]
			return orchestrator.ConsumerStays(r.Stack, c, owner.Name)
		}
		uses[c.ID] = c.Owner
	}
	r.order = r.order.Share(r.Intent.Resources, uses)
	return nil
}

// Leaves reports a container or job that rm leaves because it runs.
func (r *StackRemoval) Leaves(state string) bool {
	return r.Action == RemovalStopped && state == "running"
}

// Run does what was reviewed: a down's first hooks, the containers, its last
// hooks, the containers of jobs, then a teardown's networks, volumes and images.
// Each part is done only if all before it went well, but for the networks,
// which can go while a job's container is left. After a change whose result is
// not known nothing else is changed. Once ctx is over the container, network,
// volume or image in turn is finished and no other is begun; that is an error
// only if there was another. hooks is the engine that jobs run on.
func (r *StackRemoval) Run(ctx context.Context, engine, hooks orchestrator.Engine, s RemovalSteps) error {
	reached := map[string]bool{}
	defer func() {
		for _, o := range r.Owned {
			if o.Kind == "volume" && o.Keep == "" && !reached[o.Name] {
				s.Hold(o.Kind, o.Name, errors.New("not attempted: an earlier step did not finish"))
			}
		}
	}()
	var after func() error
	if r.Action == RemovalDown {
		var err error
		if after, err = prepareDownHooks(ctx, hooks, r.Intent, r.Config); err != nil {
			return err
		}
	}
	if r.Stopping != nil {
		if err := r.Stopping(ctx); err != nil {
			return err
		}
	}
	if err := r.containers(ctx, engine, s); err != nil {
		return err
	}
	if after != nil {
		if err := after(); err != nil {
			return err
		}
	}
	err := r.jobs(ctx, engine, s)
	if halts(ctx, err) {
		return err
	}
	if after != nil && len(r.Services) == 0 {
		r.forgetHookJobs(ctx, engine)
	}
	if err := errors.Join(err, r.owned(ctx, engine, s, err == nil, reached)); err != nil {
		return err
	}
	return r.images(ctx, engine, s)
}

// halts says that nothing else may be changed after a step that ended with err:
// what the step did is not known, or the run was cancelled.
func halts(ctx context.Context, err error) bool {
	return err != nil && (ctx.Err() != nil || !orchestrator.Answered(err))
}

// unlessRunning has rm leave a container that was started since the review. An
// engine's adapter may stop one that runs in order to remove it.
func (r *StackRemoval) unlessRunning(engine orchestrator.Engine, c orchestrator.LeavingContainer) orchestrator.LeavingContainer {
	if r.Action != RemovalStopped {
		return c
	}
	there := c.Check
	c.Check = func(ctx context.Context) (bool, error) {
		if ok, err := there(ctx); err != nil || !ok {
			return false, err
		}
		status, err := engine.ServiceStatus(ctx, c.ID)
		if errors.Is(err, orchestrator.ErrNotFound) {
			return false, nil
		}
		if err == nil && r.Leaves(status.State) {
			err = orchestrator.ErrRunning
		}
		return err == nil, err
	}
	return c
}

// containers takes away the services' containers. One that failed, or that rm
// leaves, keeps the ones it depends on. A stop or down takes several at once,
// each when all that need it are done with. Without a recipe nothing says what
// needs what, and they are taken one at a time.
func (r *StackRemoval) containers(ctx context.Context, engine orchestrator.Engine, s RemovalSteps) error {
	resources := r.Intent.Resources
	errs := make([]error, len(resources))
	var halted atomic.Bool
	together := r.Config != nil && (r.Action == RemovalStop || r.Action == RemovalDown)
	waits := func(i, j int) bool {
		return r.order.Waits(resources[i].Service, resources[j].Service) || r.Intent.Shares(resources[j], resources[i])
	}
	dag.SideBySide(ctx, together, len(resources), waits, func(i int) func() error {
		c := resources[i]
		if r.Settled[c.ID] {
			return nil
		}
		if r.Leaves(r.States[c.ID]) {
			r.order.KeepPrerequisites(c.Service)
			return nil
		}
		if err := r.order.Check(c.Service); err != nil {
			s.Hold("container", c.Name, err)
			errs[i] = err
			return nil
		}
		leaving := r.unlessRunning(engine, r.Intent.Leaving(engine, c, r.Action != RemovalStopped, r.Action != RemovalStop))
		leaving.Halted = halted.Load
		return func() error {
			return dag.Whole(ctx, dag.StopGrace(nil, r.Intent.Lives[c.ID]), func(ctx context.Context) error {
				unknown := true // as it stays after a panic
				defer func() {
					if unknown {
						halted.Store(true)
					}
				}()
				err := s.Container(ctx, leaving)
				unknown = err != nil && !orchestrator.Answered(err)
				return err
			})
		}
	}, func(i int, err error) bool {
		if errors.Is(err, orchestrator.ErrRunning) {
			r.order.KeepPrerequisites(resources[i].Service)
			return false
		}
		errs[i] = err
		if halts(ctx, err) {
			return true
		}
		if err != nil {
			r.order.KeepPrerequisites(resources[i].Service)
		}
		return halted.Load()
	})
	return errors.Join(errs...)
}

// jobs takes away the containers of jobs, and with them the outcomes they
// record.
func (r *StackRemoval) jobs(ctx context.Context, engine orchestrator.Engine, s RemovalSteps) error {
	var errs []error
	for _, job := range r.Jobs {
		if job.Running && r.Action == RemovalStopped {
			continue
		}
		err := dag.Whole(ctx, dag.StopGrace(nil, nil), func(ctx context.Context) error {
			return s.Container(ctx, job.Leaving(engine, r.Action != RemovalStopped))
		})
		if errors.Is(err, orchestrator.ErrRunning) {
			continue
		}
		if halts(ctx, err) {
			return errors.Join(append(errs, err)...)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// forgetHookJobs removes the containers of the jobs that the down hooks ran,
// which were made after the review: no record stays once a whole stack is gone.
// It takes only one that the engine says has ended. One that stays fails
// nothing: the next down lists it.
func (r *StackRemoval) forgetHookJobs(ctx context.Context, engine orchestrator.Engine) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	jobs, _ := orchestrator.StackJobs(ctx, engine, r.Stack)
	for _, job := range jobs {
		if !job.Running {
			_ = engine.RemoveJob(ctx, job.ID)
		}
	}
}

// owned removes the networks and volumes that were reviewed, each only if it is
// still what it was and nothing uses it. Without gone a container of the stack
// is left, and no volume is touched.
func (r *StackRemoval) owned(ctx context.Context, engine orchestrator.Engine, s RemovalSteps, gone bool, reached map[string]bool) error {
	var errs []error
	for _, o := range r.Owned {
		volume := o.Kind == "volume"
		if o.Keep != "" {
			s.Hold(o.Kind, o.Name, errors.New(o.Keep))
		}
		if o.Keep != "" || volume && !gone {
			continue
		}
		var kept string
		err := dag.Whole(ctx, 0, func(ctx context.Context) error {
			if volume {
				reached[o.Name] = true
			}
			return s.Change(ctx, o.Kind, o.Name, func(ctx context.Context) (_ string, err error) {
				kept, err = o.Remove(ctx, engine, r.scope)
				return kept, err
			})
		})
		// Any error means that what the engine did is not known, or a cancel.
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		if volume && kept != "" {
			errs = append(errs, fmt.Errorf("%w: %s: %s", errVolumeKept, o.Name, kept))
		}
	}
	return errors.Join(errs...)
}

// images removes the images that were reviewed. The tags Dill made of replaced
// ones go first: the engine removes none by ID while it has another name. One
// that something still needs is kept, and the teardown has done what it can.
func (r *StackRemoval) images(ctx context.Context, engine orchestrator.Engine, s RemovalSteps) error {
	var errs []error
	// remove says whether to stop there.
	remove := func(name string, do func(context.Context) error) bool {
		err := dag.Whole(ctx, 0, func(ctx context.Context) error {
			return s.Change(ctx, "image", name, func(ctx context.Context) (string, error) {
				err := do(ctx)
				if orchestrator.Answered(err) && errors.Is(err, orchestrator.ErrImageKept) {
					return err.Error(), nil
				}
				return "", err
			})
		})
		errs = append(errs, err)
		return halts(ctx, err)
	}
	for _, k := range r.Tags {
		// By name and never forced, so no other name and no container goes.
		if remove(k.Ref, func(ctx context.Context) error { return engine.RemoveImage(ctx, k.Ref, false) }) {
			return errors.Join(errs...)
		}
	}
	for _, image := range r.Images {
		if remove(image.Name, func(ctx context.Context) error { return r.image(ctx, engine, image) }) {
			break
		}
	}
	return errors.Join(errs...)
}

// image removes one image of the recipe, if its tag still names it: one whose
// tag is gone may be known by a name nobody reviewed. Forced, or beside a
// snapshot's tag alone, only the recipe's tag goes, and the engine refuses it
// while any container uses the image.
func (r *StackRemoval) image(ctx context.Context, engine orchestrator.Engine, image ImageRef) error {
	current, err := engine.LocalImageID(ctx, image.Name, "")
	if err != nil {
		return err
	}
	if current != image.ID {
		return movedTag(image.Name)
	}
	force := r.ForceImages
	if !force {
		if force, err = orchestrator.HeldBySnapshot(ctx, engine, image.ID); err != nil {
			return err
		}
	}
	if force {
		return engine.RemoveImage(ctx, image.Name, true)
	}
	return engine.RemoveImage(ctx, image.ID, false)
}
