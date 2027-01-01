package host

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/secretfiles"
	"github.com/umayr/brine/dill/internal/takeover"
)

const redactedValue = "[redacted]"

// Plan evaluates the recipe and compares it with the engine. It changes
// nothing, takes no lock and records nothing. Failures are an [*Error].
//
// It computes what dill up --dry-run would, and never pulls. It refuses what
// Apply would refuse before its first change: privileged services without
// AllowPrivileged, secret files that cannot be mounted, an image that is missing
// and may never be pulled, and a stack a broker manages. A manual job that has
// not succeeded is not refused here.
//
// Changes lists the declared networks and volumes, the stack's own network and
// the plain volumes that creating a container creates with it, the images Apply
// would pull, the containers, and on a whole-stack Up without Prune the containers kept of
// services the recipe no longer has. Two plans of the same state list the same
// changes in the same order. An image that always pulls is compared as it is
// here now, so a service with [VerbNone] is recreated if Apply pulls a newer
// one.
//
// This version plans [Up], [Stop], [Down], [Remove], [Teardown], [Start],
// [Restart], [Job], [JobStart], [Recover] and [Save].
func (h *Host) Plan(ctx context.Context, request Request) (Plan, error) {
	if err := checkShip(request); err != nil {
		return Plan{}, err
	}
	plan, _, known := actionSteps(request.Action)
	if !known {
		return Plan{}, errUnknownAction()
	}
	return plan(h, ctx, request)
}

func errUnknownAction() error {
	return &Error{Reason: ReasonUnsupported, Detail: "this version knows up, stop, down, rm, teardown, start, restart, job, job_start, recover and save only"}
}

// actionSteps is what plans an action and what applies it. It is the one list of
// the actions there are: none is a default, and an empty one is not known.
func actionSteps(action Action) (plan func(*Host, context.Context, Request) (Plan, error), apply func(*applyRun, context.Context) (Result, error), known bool) {
	switch action {
	case Up:
		return (*Host).planUp, (*applyRun).runUp, true
	case Stop, Down, Remove, Teardown:
		return (*Host).planRemoval, (*applyRun).runRemoval, true
	case Start, Restart:
		return (*Host).planStart, (*applyRun).runStart, true
	case Job, JobStart:
		return (*Host).planJob, (*applyRun).runJob, true
	case Recover:
		return (*Host).planRecover, (*applyRun).runRecover, true
	case Save:
		return (*Host).planSave, (*applyRun).runSave, true
	}
	return nil, nil, false
}

func (h *Host) planUp(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareUp(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	// The plan stands without the list: it only tells where the recipe comes from.
	prepared.plan.Imports, err = Imports(ctx, h.evaluation(request), *request.Recipe)
	prepared.plan.ImportsUnknown = err != nil
	return prepared.plan, nil
}

func (h *Host) planRemoval(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareRemoval(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

func (h *Host) planStart(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareStart(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

func (h *Host) planJob(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareJob(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

func (h *Host) planRecover(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareRecover(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

func (h *Host) planSave(ctx context.Context, request Request) (Plan, error) {
	prepared, err := h.prepareSave(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	return prepared.plan, nil
}

// preparedUp is a reviewed deployment: what to run and what it would do.
type preparedUp struct {
	plan     Plan
	engineID string
}

// evaluated is a request whose recipe has been evaluated and checked.
type evaluated struct {
	request       Request
	cfg           *config.DillConfig
	stack         string
	values        []string // what must not leave in text
	declaresFiles bool
	// root and bindRoot are the project's directory with links resolved and the
	// recipe's BindRoot; ship is what ShipBinds would do, made under the locks
	// for an Apply.
	root, bindRoot string
	ship           *shipPlan
	// unchecked are the secrets of a draft that have no usable file.
	unchecked []string
	arriving  []string // the volumes a move brings before this is deployed
	// held are the containers that could be taken over, and taken those the
	// request does.
	held  []takeover.Container
	taken []core.Taken
	made  []core.Made // the containers that take-over creates
	given config.GivenDefaults
}

func (h *Host) prepareUp(ctx context.Context, request Request) (*preparedUp, error) {
	ev, err := h.evaluate(ctx, request)
	if err != nil {
		return nil, err
	}
	up, err := h.dryRun(ctx, ev)
	if err != nil {
		return nil, err
	}
	return up, h.upRuns(ctx, ev, up)
}

// evaluate checks a request, evaluates its recipe and validates the result.
// It reads no secret file and does not touch the engine.
func (h *Host) evaluate(ctx context.Context, request Request) (*evaluated, error) {
	if err := checkUp(request); err != nil {
		return nil, err
	}
	return h.evaluateRecipe(ctx, request)
}

// evaluation is how the recipe of a request is read.
func (h *Host) evaluation(request Request) ValidateOptions {
	options := h.pkl
	if request.Draft {
		options.MemoryLimit = DraftMemoryLimit
	}
	return options
}

// evaluateRecipe evaluates and validates the recipe of a request that has been
// checked for its action.
func (h *Host) evaluateRecipe(ctx context.Context, request Request) (*evaluated, error) {
	recipe := *request.Recipe
	evaluator, path, err := prepare(h.evaluation(request), recipe)
	if err != nil {
		return nil, err
	}
	cfg, err := evaluator.Load(ctx, path)
	if err != nil {
		return nil, recipeError(ctx, err, recipe, evaluator)
	}
	// As with --engine, the engine here wins over the recipe's.
	cfg.Engine = string(h.kind)
	for _, name := range request.Services {
		if cfg.Services[name] == nil {
			return nil, &Error{Reason: ReasonInvalidRequest, Detail: "the recipe has no service " + name}
		}
	}
	stack := request.Stack
	declaresFiles := config.HasSecretDeclarations(cfg)
	// As with up, only a service or job that is granted a secret ties the
	// files to the configuration's own name.
	granted := false
	for _, w := range cfg.StorageWorkloads() {
		granted = granted || w.Workload != nil && len(w.Workload.Secrets) > 0
	}
	if granted && cfg.Name != "" && cfg.Name != stack {
		return nil, &Error{Reason: ReasonInvalidRequest, Detail: otherName(cfg.Name, stack, recipe.Variables)}
	}
	shown := []string{stack}
	for name, service := range cfg.Services {
		shown = append(shown, name, service.EffectiveContainerName(stack, name))
	}
	values := config.KnownValues(recipe.Variables, marshal(cfg), shown...)
	if err := config.ValidateNames(cfg, stack); err != nil {
		return nil, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), values)}
	}
	ev := &evaluated{request: request, cfg: cfg, stack: stack, values: values, declaresFiles: declaresFiles,
		root: evaluator.Root, bindRoot: recipe.BindRoot}
	if err := h.pin(ev); err != nil {
		return nil, err
	}
	if err := h.giveDefaults(ctx, ev); err != nil {
		return nil, err
	}
	if err := checkSkips(cfg, request); err != nil {
		return nil, err
	}
	if err := checkRestore(cfg, request); err != nil {
		return nil, err
	}
	// What is planned or run may name an image nothing uses yet. A draft is not
	// noted: nobody has accepted it.
	if !request.Draft {
		if err := h.state.NoteImages(ctx, stack, cfg.ImageRefs(), false); err != nil {
			return nil, journalError(err)
		}
	}
	return ev, nil
}

// secretFiles resolves the files the recipe mounts. Apply calls it only with
// the stack's secrets lock held.
func (h *Host) secretFiles(ctx context.Context, ev *evaluated) error {
	var files config.SecretFiles
	var err error
	if ev.request.Draft {
		files, ev.unchecked, err = h.secrets.ResolveFound(ev.stack, ev.cfg)
	} else {
		files, err = h.secrets.Resolve(ev.stack, ev.cfg)
	}
	if err != nil {
		return h.unavailableFiles(ctx, ev.stack, ev.cfg)
	}
	ev.cfg.Files = &files
	return nil
}

// opener opens the engine of a deployment, checks it and remembers it.
func (h *Host) opener(ev *evaluated, engine *orchestrator.Engine, engineID *string) func(context.Context, *core.Config) (core.DeployEngine, error) {
	return func(ctx context.Context, _ *core.Config) (core.DeployEngine, error) {
		opened, err := h.connect(ctx)
		if err != nil {
			return nil, err
		}
		check := func() error {
			// An engine that never answers would otherwise keep the locks.
			ctx, cancel := context.WithTimeout(ctx, ev.timeout())
			defer cancel()
			var err error
			if *engineID, err = h.identify(ctx, opened); err != nil {
				return err
			}
			if err := h.notMoving(ctx, opened, *engineID, ev.stack); err != nil {
				return err
			}
			// Before the comparison, which reads which services restart.
			if err := ev.ship.settleRestarts(ctx, opened, ev); err != nil {
				return err
			}
			if ev.cfg.Files.Any() {
				if err := opened.SecretFilesSupported(ctx); err != nil {
					return err
				}
			}
			if ev.declaresFiles {
				return orchestrator.RejectBrokerStack(ctx, opened, ev.stack)
			}
			return nil
		}
		if err := check(); err != nil {
			opened.Close()
			return nil, err
		}
		*engine = opened
		return opened, nil
	}
}

// dryRun plans an evaluated request and changes nothing.
func (h *Host) dryRun(ctx context.Context, ev *evaluated) (_ *preparedUp, err error) {
	request, cfg, stack, values := ev.request, ev.cfg, ev.stack, ev.values
	defer func() { err = ev.withHeld(err) }()
	err = h.secretFiles(ctx, ev)
	if err != nil {
		return nil, err
	}
	if err := h.checkKept(stack); err != nil {
		return nil, err
	}
	if err := h.findHeld(ctx, ev); err != nil {
		return nil, err
	}
	if ev.ship, err = h.shipping(ev); err != nil {
		return nil, err
	}
	if err := ev.checkRollback(); err != nil {
		return nil, err
	}

	var (
		engine   orchestrator.Engine
		engineID string
		computed *plan.Plan
		found    observed
		foundErr error
	)
	err = core.Deploy(ctx, cfg, core.DeployOptions{
		Stack:           stack,
		AllowPrivileged: request.AllowPrivileged,
		DryRun:          true,
		Selection:       asked(request),
		Replacement:     ev.replacement(),
		SavedData:       core.SavedData{Restore: restores(request)},
		// Deploy closes the engine it is given.
		Open: h.opener(ev, &engine, &engineID),
		Wrap: func(e core.DeployEngine) core.DeployEngine {
			return orchestrator.Awaiting{Engine: e, Volumes: ev.arriving}
		},
		Observer: core.Observer{Planned: func(p *core.Plan) {
			computed = p
			found, foundErr = observe(ctx, engine, ev, p)
			if foundErr == nil {
				foundErr = h.observeSnapshots(ctx, engine, engineID, ev, p, &found)
			}
		}},
	})
	if err = cmp.Or(err, foundErr); err != nil {
		if errors.Is(err, orchestrator.ErrPrivilegeDenied) && !request.AllowPrivileged {
			return nil, &Error{Reason: ReasonPrivilegeRequired, Detail: detail(privileged(cfg, request), values)}
		}
		return nil, planError(ctx, err, values)
	}
	if computed == nil {
		return nil, &Error{Reason: ReasonInternal}
	}

	result, err := h.review(ev, engineID, computed, found)
	if err != nil {
		return nil, err
	}
	return &preparedUp{plan: result, engineID: engineID}, nil
}

// asked and replacement are what a deployment is planned and carried out with
// alike.
func asked(r Request) core.Selection {
	return core.Selection{Services: r.Services, NoDeps: r.NoDeps, NoPrune: !r.Prune}
}

func (ev *evaluated) replacement() core.Replacement {
	r := ev.request
	return core.Replacement{PullPolicy: pullPolicy(r), ForceRecreate: r.ForceRecreate, Restart: ev.ship.restarts(), Rollback: ev.rollback(), TakeOver: ev.taken, Made: ev.made}
}

// review is the plan of what was found, with its digest.
func (h *Host) review(ev *evaluated, engineID string, computed *plan.Plan, found observed) (Plan, error) {
	request, cfg, stack := ev.request, ev.cfg, ev.stack
	found.ship, found.restarted = ev.ship.changes(), ev.ship.restarted()
	result := Plan{Stack: stack, Action: Up, Changes: changes(cfg, stack, computed, found), Hooks: []Hook{}, Images: found.images, Held: ev.heldList()}
	markDefaults(result.Changes, ev.given)
	result.Snapshots = snapshotSteps(cfg, request, computed, found)
	result.DataUnknown = dataUnknown(found.left)
	result.Removals = planRemovals(cfg, request, result.Snapshots, found, time.Now())
	result.Checks = append(ev.checks(result.Changes, computed.Hooks, found), snapshotChecks(cfg, request, result.Snapshots, computed, found)...)
	// Unreadable records leave every command shown.
	recorded, _ := h.readSnapshots(engineID, stack)
	result.Commands, result.CommandsLeftOut = h.planCommands(cfg, recorded.Commands, func(string) bool { return true }, true)
	result.Hooks = hooksOf(computed)
	// Everything a reviewer's answer depends on. The keyed hash keeps the
	// values in it from being guessed. It holds what Plan would do, not the
	// state a container is in: a crash-looping one moves between states by
	// itself. Kept containers are left out: Apply does not touch them.
	review := marshal(struct {
		Request Request
		Stack   string
		Engine  string
		Config  json.RawMessage
		Files   any
		Jobs    map[string][]config.ResolvedSecret `json:",omitempty"`
		Plan    *core.Plan
		Live    []liveState
		Changes []Change
		Images  map[string]string `json:",omitempty"`
		// Nil for a stack that saves nothing, whose digest is as it was.
		Snapshots []SnapshotStep      `json:",omitempty"`
		Removals  map[string][]string `json:",omitempty"`
		TakeOver  []core.Taken        `json:",omitempty"`
	}{request, stack, engineID, marshal(cfg), cfg.Files.Mounts, cfg.Files.JobMounts, computed, found.live, result.Changes[:len(result.Changes)-len(found.kept)], found.created, result.Snapshots, removalDigest(result.Removals), ev.taken})
	if review == nil {
		return Plan{}, &Error{Reason: ReasonInternal}
	}
	if request.Draft {
		result.UncheckedSecrets = ev.unchecked
		return result, nil
	}
	result.Digest = h.state.Sign(review)
	return result, nil
}

// RollbackChangesFile starts the Detail of the refusal to roll back an update
// that changes a bound file whose previous content cannot go back with the
// previous containers; the file and the reason follow. A caller may tell it
// from the other refusals of a rollback by it.
const RollbackChangesFile = "this update cannot be rolled back: it changes the bound file "

// hooksOf are the hooks a deployment runs, as a plan lists them.
func hooksOf(p *plan.Plan) []Hook {
	out := []Hook{}
	for _, hook := range p.Hooks {
		out = append(out, Hook{Phase: hook.Phase, Job: hook.Job, Services: hook.Services, Manual: hook.Manual})
	}
	return out
}

// upRuns adds to the plan of an up the jobs and save schedules it changes and
// the runs that it is in the way of. The engine is asked only where there is a run.
func (h *Host) upRuns(ctx context.Context, ev *evaluated, up *preparedUp) error {
	file, err := h.readJobs(up.engineID, ev.stack)
	if err != nil {
		return err
	}
	up.plan.Jobs = h.planJobs(ev.cfg, file.Deployed)
	up.plan.SaveSchedules = planSaveSchedules(ev.cfg, file.Deployed)
	if len(file.chains()) == 0 && len(ev.cfg.Asked()) == 0 && !hooksAround(ev.cfg) {
		return nil
	}
	engine, err := h.connect(ctx)
	if err != nil {
		return planError(ctx, err, ev.values)
	}
	defer engine.Close()
	if err := h.planRuns(ctx, engine, up.engineID, ev.stack, &up.plan, ev.cfg, ev.bindRoot); err != nil {
		return planError(ctx, err, ev.values)
	}
	return nil
}

// checkRollback refuses a rollback of an update that changes a bound file where
// the previous file could not go back with the previous container: its content
// is missing or more than is kept, or the service that reads it cannot be
// replaced and put back. Everything else is kept, see [Host.keepFiles].
func (ev *evaluated) checkRollback() error {
	if !ev.rollback() || ev.ship == nil {
		return nil
	}
	refuse := func(rel, why string) error {
		return &Error{Reason: ReasonUnsupported, Detail: detail(RollbackChangesFile+rel+why, ev.values)}
	}
	var total int64
	first := ""
	for _, f := range ev.ship.all() {
		switch {
		case f.verb == VerbCreate && ev.ship.ledger.Files[f.rel].Sum != "":
			return refuse(f.rel, ", which was deployed before and is missing from the host")
		case f.verb == VerbUpdate || f.verb == VerbRemove:
			total += f.hostSize
			first = cmp.Or(first, f.rel)
		}
	}
	if total > keepMaxBytes {
		return refuse(first, fmt.Sprintf(", and the files it replaces hold more than the %d MiB that are kept for a rollback", keepMaxBytes>>20))
	}
	for _, service := range slices.Sorted(maps.Keys(ev.ship.replaced)) {
		if why := core.ReplaceRefusal(ev.cfg, service); why != "" {
			return refuse(ev.ship.replaced[service][0], ", and "+why)
		}
	}
	return nil
}

// checkShip refuses ShipBinds on an action other than Up.
func checkShip(r Request) error {
	if err := checkPins(r); err != nil {
		return err
	}
	if err := checkHostLimits(r); err != nil {
		return err
	}
	if r.Action != Up && r.Recipe != nil && r.Recipe.ShipBinds {
		return &Error{Reason: ReasonInvalidRequest, Detail: "ShipBinds applies to up only"}
	}
	return nil
}

// checkUp refuses fields that up does not have.
func checkUp(r Request) error {
	refuse := func(why string) error { return &Error{Reason: ReasonInvalidRequest, Detail: why} }
	switch {
	case r.Action != Up:
		return refuse("unknown action")
	case r.Recipe == nil:
		return refuse("up needs a recipe")
	case r.Stack == "":
		return refuse("Stack is required")
	case r.JobName != "" || r.RetryJob || r.ForceImageRemoval || r.DeleteVolumes || r.AllowBrokerRemoval || r.Recover != "":
		return refuse("a field does not apply to up")
	case r.NoDeps && len(r.Services) == 0:
		return refuse("NoDeps needs Services")
	case r.Prune && len(r.Services) > 0:
		return refuse("Prune needs the whole stack")
	case r.Rollback && r.Prune:
		return refuse("Rollback cannot bring back what Prune removes")
	case r.Pull != PullAsConfigured && r.Pull != PullAlways && r.Pull != PullMissing && r.Pull != PullNever:
		return refuse("unknown pull policy")
	case r.Timeout < 0:
		return refuse("negative timeout")
	case r.Recipe.ShipBinds && r.Recipe.BindRoot == "":
		return refuse("ShipBinds needs BindRoot")
	}
	return nil
}

// unavailableFiles reports the files a stack needs and cannot use.
func (h *Host) unavailableFiles(ctx context.Context, stack string, cfg *config.DillConfig) error {
	failure := &Error{Reason: ReasonSecretFileUnavailable}
	var grants []SecretGrant
	var conflicts []string
	for _, need := range secretfiles.Requirements(cfg) {
		grant := SecretGrant{Name: need.Name, UID: need.Grant.UID, GID: need.Grant.GID, Mode: uint32(need.Grant.Mode)}
		if need.Conflict {
			failure.Secrets = append(failure.Secrets, SecretState{SecretGrant: grant, Status: SecretConflictingGrants})
			conflicts = append(conflicts, need.ConflictText)
			continue
		}
		grants = append(grants, grant)
	}
	states, err := h.SecretStatus(ctx, stack, grants)
	if err != nil {
		failure.Detail = "a stack with secrets is named with a lowercase letter followed by up to 62 lowercase letters, digits or '-'"
		return failure
	}
	for _, state := range states {
		if state.Status != SecretPresent {
			failure.Secrets = append(failure.Secrets, state)
		}
	}
	failure.Detail = strings.Join(conflicts, " ")
	return failure
}

// liveState is what the engine had for one container when the plan was made.
// Name and Live go into the digest, so nothing that changes when a container
// restarts may be encoded here or in [orchestrator.LiveConfig].
type liveState struct {
	Name  string
	State string `json:"-"` // decides a verb, which the digest does hold
	Live  *orchestrator.LiveConfig
}

// observed is what the plan needs from the engine besides the comparison.
type observed struct {
	live  []liveState // one for each change of the comparison, in order
	pulls []Change
	kept  []Change
	ship  []Change // files and folders ShipBinds puts into BindRoot
	// restarted is the files each service is restarted for.
	restarted map[string][]string
	// makes are the stack's own network and the plain named volumes that are
	// created with the containers.
	makes []Change
	// images are what the recipe runs and created the local image of each
	// service a container is created for.
	images  []PlanImage
	created map[string]string
	disk    *Check // the engine's data disk, when it is not fine
	// What a snapshot block needs: the image a service without a container was
	// last run with, which of them run, and who else writes what they mount.
	lastImages map[string]string
	runs       map[string]bool
	shared     map[string][]string
	left       map[string]*leftover // what earlier saves and restores left behind
	stops      map[string][]string  // running containers a restore stops
	anonymous  map[string]bool      // services with anonymous volumes
	records    map[string]SnapshotRecord
	history    []SnapshotRecord // in the order they were made
	notes      map[string]*restoreNote
	removals   map[string]removalSeen
	stack      string
	// published and sight are what holds host ports.
	published []orchestrator.PublishedPort
	sight     visibility
	// composed is what running Compose containers have mounted.
	writers []takeover.Writer
	users   runUsers
	// taken are the containers the request takes over, and takenHost those of
	// them in the host's network.
	taken     []core.Taken
	takenHost map[string]bool
	// staysDown says that the engine does not start unless-stopped at boot.
	staysDown bool
}

// usersOf is who the services and jobs run as, for the folders Dill makes. It
// only informs a warning, so an image that cannot be read is left unknown.
func usersOf(ctx context.Context, engine orchestrator.Engine, ev *evaluated) runUsers {
	out := runUsers{map[string]string{}, map[string]string{}}
	of := func(user, platform, image string) string {
		if user == "" && ev.ship != nil && len(ev.ship.folders) > 0 {
			user, _ = engine.ImageUser(ctx, image)
		}
		return user
	}
	for name, s := range ev.cfg.Services {
		out.services[name] = of(s.User, s.Platform, s.ImageRef())
	}
	for name, j := range ev.cfg.Jobs {
		if j.RunIn == "" {
			out.jobs[name] = of(j.User, "", j.ImageRef())
		}
	}
	return out
}

func observe(ctx context.Context, engine orchestrator.Engine, ev *evaluated, p *plan.Plan) (observed, error) {
	cfg, stack, request, values := ev.cfg, ev.stack, ev.request, ev.values
	var out observed
	var err error
	engine = ev.planning(engine)
	out.taken = ev.taken
	out.takenHost = map[string]bool{}
	for _, c := range ev.held {
		if c.HostNetwork {
			out.takenHost[c.Name] = true
		}
	}
	if err := checkPinned(ctx, engine, ev, p); err != nil {
		return out, err
	}
	if out.live, err = containers(ctx, engine, cfg, stack, p); err != nil {
		return out, err
	}
	if err := strandedBinds(cfg, stack, out.live, values, ev.reproduces); err != nil {
		return out, err
	}
	if out.pulls, err = pulls(ctx, engine, cfg, request, p); err != nil {
		return out, err
	}
	if out.makes, err = makes(ctx, engine, cfg, stack, p); err != nil {
		return out, err
	}
	if len(request.Services) == 0 && !request.Prune {
		if out.kept, err = kept(ctx, engine, cfg, stack); err != nil {
			return out, err
		}
	}
	if out.images, err = images(ctx, engine, cfg, request); err != nil {
		return out, err
	}
	if out.created, err = createdImages(ctx, engine, cfg, p); err != nil {
		return out, err
	}
	if out.published, err = engine.ListPublishedPorts(ctx); err != nil {
		return out, err
	}
	// Only a note depends on it, so an engine that does not say stops no plan.
	boots, err := engine.StartsUnlessStopped(ctx)
	out.staysDown = err == nil && !boots
	out.sight = look(ctx, engine)
	out.users = usersOf(ctx, engine, ev)
	// Recorded images are going back, which a full disk never stops.
	if request.MinFreeDisk > 0 && request.Images == nil && request.Restore == nil {
		facts, err := engine.HostFacts(ctx)
		if err != nil {
			return out, err
		}
		out.disk = CheckDisk(facts.DataRoot, request.MinFreeDisk)
	}
	// The data check is of what this starts, and reading for it asks volume
	// drivers, which a plan that starts nothing does not.
	var started []string
	for _, c := range changes(ev.cfg, ev.stack, p, out) {
		if c.Resource.Kind == Container && startsContainer(c.Verb) {
			started = append(started, c.Resource.Service)
		}
	}
	if len(started) > 0 {
		if out.writers, err = takeover.Writers(ctx, engine, takeover.Scope{Stack: ev.stack, Config: ev.cfg, Services: started, NoDeps: true}); err != nil {
			return out, err
		}
		// What is stopped for this up writes nothing beside it.
		out.writers = slices.DeleteFunc(out.writers, func(w takeover.Writer) bool {
			return slices.ContainsFunc(out.taken, func(t core.Taken) bool { return t.ID == w.ID })
		})
	}
	return out, nil
}

// containers reads every container the plan speaks of.
func containers(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack string, p *plan.Plan) ([]liveState, error) {
	out := make([]liveState, 0, len(p.Changes))
	for _, change := range p.Changes {
		item := liveState{Name: containerName(cfg, stack, change)}
		live, err := engine.InspectConfig(ctx, item.Name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			out = append(out, item)
			continue
		}
		if err != nil {
			return nil, err
		}
		status, err := engine.ServiceStatus(ctx, item.Name)
		if err != nil {
			return nil, err
		}
		if status != nil {
			item.State = status.State
		}
		item.Live = live
		out = append(out, item)
	}
	return out, nil
}

// pulls lists the images Apply would pull, as up does: every selected service
// that always pulls, and the missing images of what is created or run.
func pulls(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, request Request, p *plan.Plan) ([]Change, error) {
	found := map[string]*Change{}
	need := func(image, platform, policy string, creates bool, service, job string) error {
		if policy != "always" {
			if !creates {
				return nil
			}
			exists, err := engine.ImageExists(ctx, image, platform)
			if err != nil {
				return err
			}
			if exists {
				return nil
			}
			if policy == "never" {
				return &Error{Reason: ReasonImageUnavailable, Detail: "image " + image + " is not here and may not be pulled"}
			}
		}
		change := found[image]
		if change == nil {
			change = &Change{Resource: Resource{Kind: Image, Name: image}, Verb: VerbPull}
			found[image] = change
		}
		if service != "" {
			change.Services = append(change.Services, service)
		}
		if job != "" {
			change.Jobs = append(change.Jobs, job)
		}
		return nil
	}
	for _, change := range p.Changes {
		if change.Kind == plan.KindRemove {
			continue
		}
		service := cfg.Services[change.Service]
		creates := change.Kind == plan.KindCreate || change.Kind == plan.KindRecreate
		policy := cmp.Or(pullPolicy(request), service.PullPolicy)
		if err := need(service.ImageRef(), service.Platform, policy, creates, change.Service, ""); err != nil {
			return nil, err
		}
	}
	for _, hook := range p.Hooks {
		if job := cfg.Jobs[hook.Job]; job != nil && job.RunIn == "" && job.PinnedImage == "" && !hook.Manual {
			if err := need(job.Image, "", job.PullPolicy, true, "", hook.Job); err != nil {
				return nil, err
			}
		}
	}
	out := make([]Change, 0, len(found))
	for _, image := range slices.Sorted(maps.Keys(found)) {
		change := *found[image]
		slices.Sort(change.Services)
		slices.Sort(change.Jobs)
		change.Jobs = slices.Compact(change.Jobs)
		out = append(out, change)
	}
	return out, nil
}

// makes lists what creating the plan's containers creates with them: the
// stack's own network, if the recipe uses it, and each plain named volume a
// created service mounts, when it is not there yet. A plan that creates no
// container lists none, and neither does one for what exists. What cannot be
// read is an error, never taken as missing.
func makes(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack string, p *plan.Plan) ([]Change, error) {
	var creating []string
	for _, change := range p.Changes {
		if change.Kind == plan.KindCreate || change.Kind == plan.KindRecreate {
			creating = append(creating, change.Service)
		}
	}
	if len(creating) == 0 {
		return nil, nil
	}
	slices.Sort(creating)
	var out []Change
	listed := func(kind ResourceKind, name string) bool {
		return slices.ContainsFunc(out, func(c Change) bool { return c.Resource.Kind == kind && c.Resource.Name == name }) ||
			kind == Network && slices.ContainsFunc(p.Networks, func(n plan.NetworkAction) bool { return n.Name == name }) ||
			kind == Volume && slices.ContainsFunc(p.Volumes, func(v plan.VolumeAction) bool { return v.Name == name })
	}
	if cfg.UsesStackNetwork() && !listed(Network, stack) {
		found, err := engine.InspectNetwork(ctx, stack)
		if err != nil {
			return nil, err
		}
		if found == nil {
			out = append(out, Change{Resource: Resource{Kind: Network, Name: stack}, Verb: VerbCreate})
		}
	}
	for _, service := range creating {
		volumes, err := cfg.Services[service].NormalizedVolumes()
		if err != nil {
			return nil, &Error{Reason: ReasonInvalidConfig, Detail: "the volumes of service " + service + " cannot be read"}
		}
		for _, v := range volumes {
			name := v.EngineName(stack)
			// One with settings of its own is listed by the comparison, and an
			// external one is never created.
			if v.Type != "volume" || v.Declaration != nil || v.External || name == "" || listed(Volume, name) {
				continue
			}
			found, err := engine.InspectVolume(ctx, name)
			if err != nil {
				return nil, err
			}
			if found == nil {
				out = append(out, Change{Resource: Resource{Kind: Volume, Name: name}, Verb: VerbCreate})
			}
		}
	}
	return out, nil
}

// kept lists the stack's containers of services the recipe does not have. Each
// says whether it runs, and which of the recipe's services mount what it mounts:
// two writing one volume, as after a rename, can ruin it.
func kept(ctx context.Context, engine orchestrator.Engine, cfg *config.DillConfig, stack string) ([]Change, error) {
	wanted := map[string]bool{}
	for name, service := range cfg.Services {
		wanted[service.EffectiveContainerName(stack, name)] = true
	}
	names, err := engine.ListStack(ctx, stack)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	var out []Change
	for _, name := range names {
		if wanted[name] {
			continue
		}
		live, err := engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		status, err := engine.ServiceStatus(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		change := Change{Resource: Resource{Kind: Container, Name: name, Service: live.SystemLabels["dill.service"]}, Verb: VerbKeep}
		change.Detail = "the recipe no longer has service " + change.Resource.Service
		switch {
		case status == nil || status.State == "":
			change.Detail += "; whether it runs is not known"
		case status.State == "running" || status.State == "restarting" || status.State == "paused":
			change.Detail += "; it is still running"
		default:
			change.Detail += "; it is " + status.State
		}
		services, shared, err := sharedMounts(cfg, stack, live)
		if err != nil {
			return nil, err
		}
		if len(services) > 0 {
			change.Services = services
			change.Detail += "; it shares " + strings.Join(shared, ", ") + " with " + strings.Join(services, ", ")
		}
		out = append(out, change)
	}
	return out, nil
}

// sharedMounts are the services of the recipe that mount a volume or folder a
// container has, and which. What neither of the two can write does not count,
// and neither does an anonymous volume.
func sharedMounts(cfg *config.DillConfig, stack string, live *orchestrator.LiveConfig) (services, shared []string, err error) {
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		volumes, err := cfg.Services[name].NormalizedVolumes()
		if err != nil {
			return nil, nil, &Error{Reason: ReasonInvalidConfig, Detail: "the volumes of service " + name + " cannot be read"}
		}
		for _, want := range volumes {
			source := want.EngineName(stack)
			if want.Type == "tmpfs" || source == "" {
				continue
			}
			if !slices.ContainsFunc(live.Volumes, func(had config.VolumeMount) bool {
				return had.Type == want.Type && had.Source == source && !(had.ReadOnly && want.ReadOnly)
			}) {
				continue
			}
			if !slices.Contains(services, name) {
				services = append(services, name)
			}
			if !slices.Contains(shared, source) {
				shared = append(shared, source)
			}
		}
	}
	return services, shared, nil
}

// privileged says which of the services up would run need authorization.
func privileged(cfg *config.DillConfig, request Request) string {
	chosen := map[string]bool{}
	var choose func(string)
	choose = func(name string) {
		if chosen[name] || cfg.Services[name] == nil {
			return
		}
		chosen[name] = true
		if !request.NoDeps {
			for _, dependency := range cfg.Services[name].DependsOn {
				choose(dependency)
			}
		}
	}
	for _, name := range request.Services {
		choose(name)
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		if (len(request.Services) == 0 || chosen[name]) && cfg.Services[name].RequiresPrivilege() {
			out = append(out, name+" ("+cfg.Services[name].PrivilegeReason()+")")
		}
	}
	return "services need AllowPrivileged: " + strings.Join(out, ", ")
}

// containerName is the engine name of a change. A removal is of a container the
// recipe no longer has, and names it.
func containerName(cfg *config.DillConfig, stack string, change plan.Change) string {
	if change.Kind == plan.KindRemove {
		return change.Service
	}
	return cfg.Services[change.Service].EffectiveContainerName(stack, change.Service)
}

// restartNames is what a plan says of the files a service restarts for: up to
// three names and how many more, short since it is stored with the plan.
func restartNames(files []string) string {
	const named = 3
	text := strings.Join(files[:min(len(files), named)], ", ")
	if more := len(files) - named; more > 0 {
		text += fmt.Sprintf(" and %d more", more)
	}
	return text
}

func changes(cfg *config.DillConfig, stack string, p *plan.Plan, found observed) []Change {
	live := found.live
	out := []Change{}
	declared := func(kind ResourceKind, name, action string) {
		verb := VerbNone
		if strings.HasPrefix(action, "create") {
			verb = VerbCreate
		}
		out = append(out, Change{Resource: Resource{Kind: kind, Name: name}, Verb: verb, External: action == "reuse external"})
	}
	for _, network := range p.Networks {
		declared(Network, network.Name, network.Action)
	}
	for _, volume := range p.Volumes {
		declared(Volume, volume.Name, volume.Action)
	}
	out = append(out, found.makes...)
	out = append(out, found.ship...)
	out = append(out, found.pulls...)
	for _, t := range found.taken {
		out = append(out, Change{Resource: Resource{Kind: Container, Name: t.Name, Service: t.Service}, Verb: VerbTakeOver,
			Detail: "stopped and kept as " + orchestrator.TakenName(t.Name)})
	}
	for i, change := range p.Changes {
		item := Change{Resource: Resource{Kind: Container, Name: live[i].Name, Service: change.Service}, Verb: VerbNone}
		switch change.Kind {
		case plan.KindCreate:
			item.Verb = VerbCreate
		case plan.KindRecreate:
			item.Verb = VerbRecreate
		case plan.KindRestart:
			item.Verb = VerbRestart
		case plan.KindRemove:
			item.Verb, item.Resource.Service = VerbRemove, ""
			if live[i].Live != nil {
				item.Resource.Service = live[i].Live.SystemLabels["dill.service"]
			}
		case plan.KindNoop:
			if stopped(live[i]) && !ranToCompletion(cfg, change.Service, live[i].State) {
				item.Verb = VerbStart
			}
		}
		for _, diff := range plan.Readable(change.Diffs) {
			item.Fields = append(item.Fields, Field{Name: diff.Field, Before: diff.Before, After: diff.After,
				Redacted: diff.Before == redactedValue || diff.After == redactedValue})
			if diff.Field == "reason" && diff.After == restartReason {
				item.Detail = restartNames(found.restarted[change.Service])
			}
		}
		out = append(out, item)
		if item.Verb != VerbRecreate {
			continue
		}
		// The new container mounts the anonymous volumes of the old one.
		for _, v := range change.Kept {
			out = append(out, Change{Resource: Resource{Kind: Volume, Name: v.Name, Service: change.Service}, Verb: VerbKeep,
				Fields: []Field{{Name: "target", Before: v.Target, After: v.Target}}})
		}
	}
	return append(out, found.kept...)
}

// stopped reports a container up would start. One the engine is about to
// restart is not, see [orchestrator.RestartPending].
func stopped(c liveState) bool {
	policy := ""
	if c.Live != nil {
		policy = c.Live.RestartPolicy
	}
	return c.State != "" && c.State != "running" && !orchestrator.RestartPending(c.State, policy)
}

// ranToCompletion reports a one-shot service that up leaves as it is: another
// waits for it to complete, and it has exited.
func ranToCompletion(cfg *config.DillConfig, service, state string) bool {
	if state != "exited" && state != "stopped" {
		return false
	}
	for _, other := range cfg.Services {
		if slices.Contains(other.DependsOn, service) && other.Conditions[service] == config.Completed {
			return true
		}
	}
	return false
}

// planError gives a failure met while planning its reason.
func planError(ctx context.Context, err error, values []string) error {
	var failure *Error
	var lacking *orchestrator.CapabilityError
	var missing *orchestrator.MissingNetworkError
	var moving *orchestrator.MovingError
	switch {
	case ctx.Err() != nil:
		return contextError(ctx)
	case errors.As(err, &failure):
		return failure
	case errors.As(err, &moving):
		return movingError(moving.MoveMark)
	case errors.Is(err, orchestrator.ErrPrivilegeDenied):
		return &Error{Reason: ReasonPrivilegeRequired, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrDataUnknown):
		return &Error{Reason: ReasonDataUnknown, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrSnapshotRunning):
		return &Error{Reason: ReasonSnapshotFailed, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrOwnershipConflict):
		return &Error{Reason: ReasonOwnershipConflict, Detail: detail(err.Error(), values)}
	case errors.Is(err, core.ErrRollbackUnsupported):
		return &Error{Reason: ReasonUnsupported, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrInterruptedUpdate):
		return &Error{Reason: ReasonUpdateInterrupted, Detail: detail(err.Error(), values)}
	case errors.Is(err, orchestrator.ErrSecretFilesUnsupported):
		return &Error{Reason: ReasonSecretFilesUnsupported}
	// Compute and the broker check say only this of a stack a broker manages.
	case errors.Is(err, config.ErrSecretUnavailable):
		return &Error{Reason: ReasonBrokerManaged}
	case errors.As(err, &missing):
		out := &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), values)}
		// A name made of a variable's value is not repeated.
		if remove(missing.Name, values) == missing.Name {
			out.Checks = []Check{{ID: CheckExternalNetwork, Status: CheckFail, Resource: Resource{Kind: Network, Name: missing.Name},
				Detail: "the external network does not exist", Remedy: "make the network on the engine's host"}}
		}
		return out
	case errors.As(err, &lacking):
		return &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), values), Checks: capabilityChecks(lacking, values)}
	}
	return &Error{Reason: ReasonEngineError, Detail: detail(err.Error(), values)}
}

// capabilityChecks are what the engine lacks, as checks.
func capabilityChecks(lacking *orchestrator.CapabilityError, values []string) []Check {
	out := make([]Check, 0, len(lacking.Limits))
	for _, limit := range lacking.Limits {
		resource := Resource{Kind: Container, Service: limit.Service}
		if limit.Job {
			resource = Resource{Kind: JobRun, Name: limit.Service}
		}
		out = append(out, Check{ID: limit.ID, Status: CheckFail, Resource: resource, Detail: detail(limit.Message, values)})
	}
	return out
}

// marshal returns nil for what cannot be encoded.
func marshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return data
}

// strandedBinds refuses a plan that would leave data behind: a container whose
// bind source moves from a path that holds something to one that is missing or
// an empty directory. That is what happens when relative sources resolved
// against a folder made for one request and now resolve against another, as
// with a copy of the project per request.
//
// A new source Dill itself moves the bind to, inside BindRoot or shipped, is
// not refused for being empty when ShipBinds is about to fill it, and not for
// holding data when that data is a copy of the old path's. Either way the old path
// must hold nothing the new source would not: reproduces says whether the new
// source holds or is given anything, and the first entry of the old path that it
// would not keep, which is data a container wrote there. An identical copy
// passes. A source elsewhere is the operator's own choice, and is refused only
// when it is missing or empty.
func strandedBinds(cfg *config.DillConfig, stack string, live []liveState, values []string, reproduces func(want, had string) (shipped bool, left string)) error {
	byName := map[string]*orchestrator.LiveConfig{}
	for _, item := range live {
		if item.Live != nil {
			byName[item.Name] = item.Live
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Services)) {
		svc := cfg.Services[name]
		current := byName[svc.EffectiveContainerName(stack, name)]
		if current == nil {
			continue
		}
		wanted, err := svc.NormalizedVolumes()
		if err != nil {
			return &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), values)}
		}
		for _, want := range wanted {
			if want.Type != "bind" {
				continue
			}
			for _, had := range current.Volumes {
				if had.Type != "bind" || had.Target != want.Target || had.Source == want.Source {
					continue
				}
				if !holdsData(had.Source) {
					continue
				}
				shipped, left := reproduces(want.Source, had.Source)
				switch {
				case !shipped:
					return &Error{Reason: ReasonDataLeftBehind, Detail: detail("the bind mount of service "+name+" at "+want.Target+
						" would move from "+had.Source+" to "+want.Source+", which is missing or empty: move the data first, or move "+had.Source+" aside to leave it behind", values)}
				case left != "":
					return &Error{Reason: ReasonDataLeftBehind, Detail: detail("the bind mount of service "+name+" at "+want.Target+
						" would move from "+had.Source+" to "+want.Source+", which does not keep "+left+" as it is there: move the data first, or move "+had.Source+" aside to leave it behind", values)}
				}
			}
		}
	}
	return nil
}

// holdsData is false for a path that is missing or an empty directory. A path
// that cannot be read counts as holding data.
func holdsData(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil || !info.IsDir() {
		return true
	}
	dir, err := os.Open(path)
	if err != nil {
		return true
	}
	defer dir.Close()
	_, err = dir.Readdirnames(1)
	return !errors.Is(err, io.EOF)
}
