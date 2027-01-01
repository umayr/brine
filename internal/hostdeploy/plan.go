package hostdeploy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// PlanInput is what a review is made from: what every request has, then what
// only some actions take. Plan refuses an option its action does not take.
type PlanInput struct {
	// Stack is the stack planned; name is what the host knows it by, filled in
	// from the stack.
	Stack      store.StackID
	name       string
	Host       string
	Actor      string
	Entrypoint string
	Variables  map[string]string
	Source     Source
	Timeout    time.Duration
	// NotStopped are services that a start does not name and that nobody
	// stopped: they were down for their storage.
	NotStopped []string
	// Action is up when empty.
	Action Action
	// Transient asks only what a plan would say. Nothing is saved, so a review a
	// person has open stays as it is.
	Transient bool
	// Seen says a person's own press of Plan asks, and the page shows them the
	// answer. It lets them evaluate source that is held: see AgentSourceHeld.
	Seen bool

	DeployOptions
	// Services limits a start, stop or restart to these services, as a
	// container's own buttons do. Dill finds them through the project, so a
	// request with services always sends it and never runs by labels.
	Services []string
	// NoDeps leaves what those services depend on as it is, running or not.
	NoDeps bool
	// Job names the job the job action runs. RetryJob lets Dill start it again
	// when its last attempt has no known exit: a person's explicit choice, never
	// set by Brine itself.
	Job      string
	RetryJob bool
	// Deployed starts the job as last deployed, with the files the host kept of
	// that deploy, as a save does. Only ActionJobStart takes it.
	Deployed bool
	// Recover is what the recover action keeps.
	Recover RecoverChoice
	// DeleteData asks a teardown to delete the stack's volumes too. Only a
	// person's review sets it, and applying needs the stack's name.
	DeleteData bool
	// TakeOverVolumes confirms taking over exactly these existing volumes, which
	// the caller read in a refusal. Only the API's owner routes have names to
	// send, from a field of the request. No names confirm nothing.
	TakeOverVolumes []string

	SendOptions
	// Check, when set, is asked by Automate about the plan it made. What it
	// refuses is discarded.
	Check func(*Record) error
	// SkipUnchanged makes Automate send nothing when the plan changes nothing.
	SkipUnchanged bool
	// SentOnly has ApplyReviewed return once the request is sent, without its
	// answer.
	SentOnly bool
}

// DeployOptions are what an up or an update takes.
type DeployOptions struct {
	// Pulled says that every image of an update has been pulled on the host, so
	// the plan and the apply pull nothing.
	Pulled bool
	// Rollback puts the previous containers back if the deploy fails.
	Rollback Choice
	// RollbackBySetting marks a Rollback that the stack's setting asked for,
	// not a person or a call. Automate drops it for a deploy that replaces a
	// bound file Dill cannot put back, and noRollback is what the record then
	// says.
	RollbackBySetting bool
	noRollback        string
	// RemoveSnapshots deletes, once the deploy has succeeded, the expired
	// snapshots its plan lists, by the recipe's own remove commands.
	RemoveSnapshots Choice
	// RemoveServices removes the containers of services that left the recipe,
	// never their volumes. Only a person's review sets it. Such a request has no
	// rollback, which cannot bring them back.
	RemoveServices bool
	// Recreate recreates every container, changed or not. Only a person's
	// review sets it.
	Recreate bool
	// Replace are containers Dill did not make that this deploy takes over, by
	// ID, as a review listed them. Only a person's review sets it.
	Replace []string
	// SkipSnapshots replaces these services without saving them: a person's
	// choice on a review.
	SkipSnapshots []string
	// GoBack is the request ID of an earlier successful deploy to deploy again:
	// an up of the files the host kept of it and the images it ran. Source and
	// Entrypoint are not read. Only a person's review, or their call of the API,
	// sets it.
	GoBack string
	// Restore puts snapshots back, by service and snapshot ID, and AcceptData
	// runs services on data a restore left unknown. Each is an up of an earlier
	// deploy's files and images, or a start. Only a person's review or the
	// API's restore call sets them, and applying needs the stack's name.
	Restore    map[string]string
	AcceptData []string
}

// Choice is whether a deploy asks for something that not every request can carry.
type Choice int

const (
	Never Choice = iota
	// IfSupported asks where the request can carry it: the default of a review,
	// which shows what it got before anything is sent.
	IfSupported
	// Must is never sent without.
	Must
)

// MustIf is Must for true, and Never.
func MustIf(yes bool) Choice {
	if yes {
		return Must
	}
	return Never
}

// scoped reports whether the input names services.
func (in *PlanInput) scoped() bool { return len(in.Services) > 0 }

// data reports whether the input restores or accepts data.
func (in *PlanInput) data() bool { return len(in.Restore)+len(in.AcceptData) > 0 }

// kept reports a request that runs what the host kept of the last deploy.
func (in *PlanInput) kept() bool { return in.Action == ActionSave || in.Deployed }

// MaxJobName bounds a job name a request can carry.
const MaxJobName = 256

// request builds what is sent. A stop or down may have no recipe: Dill then finds
// the stack's containers by their labels.
func request(in *PlanInput, snapshot string) *agentapi.DeployRequest {
	req := &agentapi.DeployRequest{Action: protoActions[in.Action], Stack: in.name, Services: in.Services, NoDeps: in.NoDeps, Pull: pullPolicy(in.Action, in.Pulled)}
	waits := false // for health; Dill refuses a timeout on the other actions
	switch in.Action {
	case ActionUp, ActionUpdate:
		waits = true
		req.Rollback, req.RemoveSnapshots = in.Rollback == Must, in.RemoveSnapshots == Must
		req.Prune, req.ForceRecreate, req.TakeOver = in.RemoveServices, in.Recreate, in.Replace
		req.SkipSnapshots, req.Restore, req.AcceptData = in.SkipSnapshots, in.Restore, in.AcceptData
	case ActionStart:
		waits = true
		req.AcceptData = in.AcceptData
	case ActionRestart:
		waits = true
	case ActionTeardown:
		req.DeleteVolumes = in.DeleteData
	case ActionRecover:
		req.Recover = protoChoices[in.Recover]
	case ActionJob, ActionJobStart:
		req.JobName, req.RetryJob = in.Job, in.RetryJob
	case ActionSave:
		// Dill takes no timeout: each snapshot block has its own.
		req.RemoveSnapshots = in.RemoveSnapshots == Must
	}
	if snapshot != "" {
		req.Recipe = &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: in.Entrypoint}
	}
	if in.Timeout > 0 && waits {
		req.Timeout = durationpb.New(in.Timeout)
	}
	return req
}

// check refuses an option that the action does not take, and a request that
// whoever asks may not make.
func (in *PlanInput) check(ctx context.Context) error {
	up, deploys, data := in.Action == ActionUp, IsDeploy(in.Action), in.data()
	_, chosen := protoChoices[in.Recover]
	switch {
	// A save that names services is a schedule's, of those that are due.
	case in.scoped() && in.Action != ActionStart && in.Action != ActionStop && in.Action != ActionRestart && in.Action != ActionSave:
		return ErrServices
	case IsJob(in.Action) != (in.Job != ""), !IsJob(in.Action) && in.RetryJob, len(in.Job) > MaxJobName,
		in.Deployed && in.Action != ActionJobStart:
		return ErrJobName
	case chosen != (in.Action == ActionRecover), !chosen && in.Recover != "":
		return ErrRecoverChoice
	case in.Rollback == Must && !deploys:
		return ErrRollbackAction
	case in.GoBack != "" && (!up || !ValidRequestID(in.GoBack)):
		return &GoBackError{"only a deploy can go back to an earlier one"}
	// A request can restore one service and accept another, never both of one:
	// Dill refuses to go on while any of them is left unknown.
	case data && (!up || in.Rollback == Must || slices.ContainsFunc(in.AcceptData, func(n string) bool { return in.Restore[n] != "" })):
		return ErrDataRequest
	case len(in.SkipSnapshots) > 0 && !deploys:
		return ErrDataRequest
	case in.RemoveServices && (!deploys || in.Rollback == Must):
		return ErrRemoveServicesRequest
	case in.Recreate && (!up || data):
		return ErrRecreateRequest
	case len(in.Replace) > 0 && (in.Action != ActionUp || data || in.RemoveServices):
		return ErrReplaceRequest
	case len(in.Replace) > 0 && !personHere(ctx):
		return ErrReplaceByPerson
	// What is in the way may be another stack's, which a person held to chosen
	// stacks does not see.
	case len(in.Replace) > 0 && !auth.MayTakeOver(ctx):
		return ErrOwnerOnly
	case in.DeleteData && in.Action != ActionTeardown:
		return ErrDeleteDataRequest
	case (in.Action == ActionTeardown || data || len(in.SkipSnapshots)+len(in.RestoreUnrecorded) > 0 || len(in.TakeOverVolumes) > 0) && !auth.OwnerAct(ctx):
		return ErrOwnerOnly
	case in.RemoveSnapshots == Must && !in.canRemove():
		return ErrRemovalRequest
	}
	return nil
}

// canRollBack reports whether the request can put containers back. One that
// restores or accepts data cannot: a rollback restores containers, not data.
func (in *PlanInput) canRollBack() bool { return IsDeploy(in.Action) && !in.data() }

// canRemove reports whether the request can delete expired snapshots. Going back
// may need what is stored, as a restore does, so neither deletes anything.
func (in *PlanInput) canRemove() bool {
	return (IsDeploy(in.Action) || in.Action == ActionSave) && !in.data() && in.GoBack == ""
}

// Plan uploads the project and asks the host for a plan, which becomes a
// reviewed record. It never changes the stack.
func (s *Service) Plan(ctx context.Context, in PlanInput) (*Record, error) {
	// A stack that is gone is refused under its lock.
	in.name, _ = s.nameOf(in.Stack)
	audit.NoteTarget(ctx, in.Host, in.name, "")
	action, err := normalAction(in.Action)
	if err != nil {
		return nil, err
	}
	in.Action = action
	if err := in.check(ctx); err != nil {
		return nil, err
	}
	unlock, err := bounded(ctx, PlanAnswerTimeout, PhaseStack, func(ctx context.Context) (func(), error) {
		return s.lockCtx(ctx, in.Stack)
	})
	if err != nil {
		return nil, err
	}
	defer unlock()
	p := &planning{Service: s, in: in}
	for _, step := range []func(context.Context) error{p.admit, p.describeHost, p.ask, p.judge} {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	rec, err := p.record(ctx)
	if err != nil {
		return nil, err
	}
	p.noteSame(rec)
	if in.Transient {
		return rec, nil
	}
	return p.save(ctx, rec)
}

// planning is one Plan, under the stack's lock. Its steps fill it in, in the
// order Plan has them.
type planning struct {
	*Service
	in PlanInput

	// admit
	readAt    time.Time // before anything of the stack was read
	born      time.Time
	protected bool // the stack needs a second person
	chosen    dataChoice

	// describeHost
	client agentapi.HostServiceClient
	desc   *agentapi.DescribeResponse

	// ask
	req      *agentapi.DeployRequest // without the variables' values
	plan     *agentapi.DeployPlan
	upload   *agentapi.UploadProjectResponse // nil without the current project
	files    string                          // its Digests.Files
	fallback Fallback                        // why a stop or down is without it
	earlier  *Record                         // the deploy whose project it is instead

	// judge
	found   onHost
	foreign bool // Brine did not deploy what this acts on
}

// admit refuses what may not be planned now, before the host is asked anything.
func (p *planning) admit(ctx context.Context) (err error) {
	p.readAt = time.Now().UTC()
	if p.born, err = p.mayAct(ctx, p.in.Stack); err != nil {
		return err
	}
	if err := p.unblocked(p.in.Stack, p.born); err != nil {
		return err
	}
	approval, err := p.approval(p.in.Stack)
	if err != nil {
		return err
	}
	p.protected = approval != nil && approval.Required
	// upload asks again, once the files are read.
	if p.in.Action != ActionRecover && !p.in.kept() && !p.in.byLabels(ctx) {
		if err := p.mayEvaluate(ctx, p.in); err != nil {
			return err
		}
	}
	if !p.in.data() {
		return nil
	}
	if p.chosen, err = p.prepareData(ctx, &p.in); err != nil {
		return err
	}
	if p.chosen.start {
		// It takes the project as it is.
		p.in.Action, p.in.Services = ActionStart, slices.Clone(p.in.AcceptData)
	}
	return nil
}

// describeHost asks the host whether it can deploy and settles what the request
// asks of it.
func (p *planning) describeHost(ctx context.Context) (err error) {
	if p.client, p.desc, err = p.describeInTime(ctx, p.in.Host); err != nil {
		return err
	}
	if p.in.Rollback == IfSupported {
		p.in.Rollback = MustIf(p.in.canRollBack() && !p.in.RemoveServices)
	}
	if p.in.RemoveSnapshots == IfSupported {
		p.in.RemoveSnapshots = MustIf(p.in.canRemove())
	}
	return nil
}

// judge finds out whose the stack on the host is.
func (p *planning) judge(ctx context.Context) (err error) {
	switch in := p.in; {
	// A job makes containers as a deploy does, so on a stack Brine never
	// deployed it is confirmed as a first deploy is. One run as last deployed
	// has a deploy to go by.
	case IsDeploy(in.Action), IsJob(in.Action) && !in.Deployed:
		p.found, err = bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (onHost, error) {
			return p.takeOver(ctx, p.client, in, p.born, p.plan)
		})
	case in.Host == LocalHost:
		// A local stack is Brine's own: the dill program stops and takes it down
		// without asking who deployed it, and the review still lists exactly the
		// containers it acts on.
		p.found.containers = stackOnHost(ctx, p.client, in.name)
	default:
		deployed, derr := p.Store.Deployed(in.Stack, in.Host, p.born)
		p.foreign, err = !deployed, derr
	}
	return err
}

// record is the review of the plan.
func (p *planning) record(ctx context.Context) (rec *Record, err error) {
	in, engine := p.in, p.desc.GetEngine()
	rec = &Record{
		RequestID: NewRequestID(), Stack: in.name, StackID: in.Stack, Host: in.Host, EngineID: engine.GetId(),
		ReadAt: p.readAt, Actor: in.Actor, PlannedBy: AutomaticPlanner, Action: in.Action, Fallback: p.fallback, State: StateReviewed,
		StackOnHost: p.found.containers, TakeOver: p.found.needsTakeOver(), TakeOverResources: p.found.resources, TakeOverContainers: p.found.others && p.found.needsTakeOver(),
		TakeOverVolumes: p.found.volumes, OtherVolumes: p.found.other, VolumesUnknown: p.found.volumesUnknown, NotDeployedByBrine: p.foreign,
		RootlessPodman: engine.GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN && engine.GetRootless(),
		Unrecorded:     p.chosen.unrecorded,
		NoRollback:     in.noRollback,
	}
	if p.HostName != nil {
		rec.HostName = p.HostName(in.Host)
	}
	if planner, byToken, person := auth.Who(ctx); person {
		rec.PlannedBy, rec.ByToken = planner, byToken
	}
	if p.req.GetRecipe() != nil {
		if rec.VariablesDigest, err = p.Store.Digest(in.Variables); err != nil {
			return nil, err
		}
		rec.VariableDigests = map[string]string{}
		for name, value := range in.Variables {
			if rec.VariableDigests[name], err = p.Store.Digest(map[string]string{name: value}); err != nil {
				return nil, err
			}
		}
	}
	if rec.BindingsRevision, err = p.bindings(in.Stack); err != nil {
		return nil, err
	}
	// Who changed what was sent is read after the files were, so that nobody is
	// missed, and so is whether an agent did. What is not known counts as one.
	if p.Changers != nil {
		if rec.ChangedBy, err = p.Changers(in.Stack); err != nil {
			return nil, fmt.Errorf("%w: %w", errApprovalUnread, err)
		}
	}
	rec.AgentSource = p.AgentSourceHeld(in.Stack) != nil
	rec.Scheduled, rec.NotStopped = in.Scheduled, in.NotStopped
	if rec.Request, err = protojson.Marshal(p.req); err != nil {
		return nil, err
	}
	if rec.Plan, err = protojson.Marshal(p.plan); err != nil {
		return nil, err
	}
	rec.CreatedAt = time.Now().UTC()
	switch {
	case p.earlier != nil:
		p.recordEarlier(rec)
	case p.upload != nil:
		rec.Source, rec.Revision = in.Source.Kind, in.Source.Revision
		rec.SnapshotID, rec.ArchiveDigest, rec.FilesDigest = p.upload.GetSnapshotId(), p.upload.GetDigest(), p.files
	}
	if err := p.noteLogins(rec); err != nil {
		return nil, err
	}
	if !in.Transient {
		rec.Versions = imageVersions(ctx, p.client, p.plan)
	}
	noteRecord(ctx, rec)
	return rec, nil
}

// noteLogins names in rec the saved logins that applying it sends.
func (p *planning) noteLogins(rec *Record) error {
	plan, err := p.pullPlan(rec, p.plan)
	if err != nil {
		return err
	}
	logins, err := p.planLogins(p.in.Host, supportOf(p.desc), plan)
	if err != nil {
		return err
	}
	for _, l := range logins {
		rec.SavedLogins = append(rec.SavedLogins, l.GetRegistry())
	}
	return nil
}

// recordEarlier says in rec that the source is the earlier deploy's, not the
// workspace or checkout now.
func (p *planning) recordEarlier(rec *Record) {
	from := p.earlier
	rec.Source, rec.Revision = from.Source, from.Revision
	rec.SnapshotID, rec.ArchiveDigest, rec.FilesDigest = from.SnapshotID, from.ArchiveDigest, from.FilesDigest
	if p.in.GoBack != "" {
		// Of a deploy that went back itself, when the version first ran.
		rec.GoBack, rec.GoBackFrom = from.RequestID, cmp.Or(from.GoBackFrom, &from.CreatedAt)
	}
	if p.in.data() || p.in.kept() {
		rec.Base = from.RequestID
	}
}

type besideKey struct{}

// Beside is ctx for a plan that replaces no older review: a routine can have
// more than one plan of a stack to send, one after the other.
func Beside(ctx context.Context) context.Context { return context.WithValue(ctx, besideKey{}, true) }

// save keeps rec in place of an older review that was never sent. Where a second
// person is needed, a plan that waits for one is replaced only by another such
// plan, and not by a backup's. Another person's stays until it expires or someone
// who was shown whose it is discards it. A scheduled start replaces none, and
// nor does a plan made [Beside] others.
func (p *planning) save(ctx context.Context, rec *Record) (*Record, error) {
	if p.in.Scheduled || ctx.Value(besideKey{}) != nil {
		return rec, p.Store.Save(rec)
	}
	old, err := p.Store.List(rec.StackID)
	if err != nil {
		return nil, err
	}
	// A plan may be discarded, so none removes a review that waits or takes it
	// for its own: only sending or waiting with another ends its wait.
	old = slices.DeleteFunc(old, func(o *Record) bool { return o.State != StateReviewed || o.Waits != nil })
	replaces := rec.NeedsSecondPerson()
	// One plan waits for each thing to deploy, so that a trigger or a poll that
	// asks again does not start its seven days again.
	if _, _, person := auth.Who(ctx); p.protected && !person && replaces {
		if i := slices.IndexFunc(old, func(o *Record) bool { return samePlan(o, rec) }); i >= 0 {
			return old[i], nil
		}
	}
	gone := slices.DeleteFunc(old, func(o *Record) bool {
		theirs := o.PlannedBy != rec.PlannedBy && o.PlannedBy != AutomaticPlanner && !o.Expired(time.Now())
		return p.protected && o.NeedsSecondPerson() && (!replaces || theirs)
	})
	if err := p.Store.Save(rec); err != nil {
		return nil, err
	}
	for _, o := range gone {
		_ = p.Store.Delete(o)
	}
	return rec, nil
}

// ask has the host plan the request, by what the action needs of the project.
func (p *planning) ask(ctx context.Context) (err error) {
	p.in.Source = p.in.Source.noting(p.in.Entrypoint, &p.files)
	switch from := cmp.Or(p.in.GoBack, p.chosen.base); {
	case p.in.Action == ActionUp && from != "":
		err = p.askEarlier(ctx, from)
	case p.in.kept():
		err = p.askKept(ctx)
	case p.in.Action == ActionRecover:
		// A recover takes no project: it acts on the containers that are there,
		// whether or not the stack's files can still be read.
		p.req = request(&p.in, "")
		p.plan, err = p.planAsk(ctx, p.client, p.req)
	case NeedsProject(p.in.Action) || p.in.scoped():
		err = p.askProject(ctx)
	default:
		err = p.askRemoval(ctx)
	}
	if refused := (*Refused)(nil); errors.As(err, &refused) {
		// A refusal over unknown data says whose, which no record may.
		if refused.Reason() == ReasonDataUnknown {
			p.note(ctx, p.client, p.in.Stack, p.in.Host, unknownOf(refused.Refusal.GetDataUnknown()), false)
		}
	}
	if err != nil {
		return err
	}
	// A deploy of the current source covers every service, so what it does not
	// name is not unknown. Any other plan may leave one out.
	if IsDeploy(p.in.Action) {
		p.note(ctx, p.client, p.in.Stack, p.in.Host, unknownOf(p.plan.GetDataUnknown()), !p.in.data() && p.in.GoBack == "")
	}
	return nil
}

// askEarlier plans the files the host kept of an earlier deploy, with the images
// it ran.
func (p *planning) askEarlier(ctx context.Context, id string) (err error) {
	var images, jobs map[string]string
	if p.earlier, images, jobs, err = p.earlierDeploy(ctx, p.in.Stack, p.in.Host, id); err != nil {
		if p.in.GoBack == "" { // nobody asked to go back: a restore needed it
			err = fmt.Errorf("%w: %w", ErrRestoreBase, err)
		}
		return err
	}
	old := p.earlier.request()
	if old == nil {
		return ErrUnreadable
	}
	p.in.Entrypoint = old.GetRecipe().GetEntrypoint()
	p.req = request(&p.in, p.earlier.SnapshotID)
	if err = p.limit(p.req, p.in.Host); err != nil {
		return err
	}
	maps.Copy(images, p.chosen.images)
	p.req.Images, p.req.JobImages = images, jobs
	p.plan, err = p.planProject(ctx, p.req)
	return err
}

// askProject plans the stack's project as it is now.
func (p *planning) askProject(ctx context.Context) (err error) {
	if p.upload, err = p.planUpload(ctx, p.client, p.in); err != nil {
		return err
	}
	p.req = request(&p.in, p.upload.GetSnapshotId())
	if err = p.limit(p.req, p.in.Host); err != nil {
		return err
	}
	if len(p.in.Restore) > 0 { // no earlier deploy gives the images
		if p.req.Images, p.req.JobImages, err = p.currentImages(ctx); err != nil {
			return err
		}
	}
	p.plan, err = p.planProject(ctx, p.req)
	return err
}

// askRemoval plans a stop or down with the project, falling back to the stack's
// labels when the files are held or cannot be read, or the host cannot evaluate
// them. The review says which, so nobody confirms one thinking it is the other.
// Any other refusal is the host's answer and is returned as it is.
func (p *planning) askRemoval(ctx context.Context) (err error) {
	p.fallback = FallbackSource
	if p.in.Source.Archive != nil {
		upload, err := p.planUpload(ctx, p.client, p.in)
		switch se := (*SourceError)(nil); {
		case err == nil:
			req := request(&p.in, upload.GetSnapshotId())
			if err = p.limit(req, p.in.Host); err != nil {
				return err
			}
			plan, err := p.planAsk(ctx, p.client, p.withVariables(req))
			if err == nil {
				p.upload, p.req, p.plan, p.fallback = upload, req, plan, ""
				return nil
			}
			switch ReasonOf(err) {
			case host.ReasonInvalidConfig, host.ReasonSecretUnavailable, host.ReasonDataLeftBehind, host.ReasonEvaluationFailed:
			default:
				return err
			}
			p.fallback = FallbackEvaluate
		case !errors.As(err, &se):
			// The host refused or dropped the upload. That is its answer, not a
			// project Brine could not read.
			return err
		case isHeld(err):
			p.fallback = FallbackHeld
		}
	}
	p.req = request(&p.in, "")
	if err = p.limit(p.req, p.in.Host); err != nil {
		return err
	}
	p.plan, err = p.planAsk(ctx, p.client, p.req)
	return err
}

// currentImages are the images a restore with no earlier deploy runs: of each
// restored service its snapshot's, and of every other service and job the one
// the host has for the current project now. A plan of the request without the
// restore names them. A service whose image is not on the host is named, not
// pulled.
func (p *planning) currentImages(ctx context.Context) (services, jobs map[string]string, err error) {
	probe := proto.Clone(p.req).(*agentapi.DeployRequest)
	probe.Restore = nil
	plan, err := p.planProject(ctx, probe)
	if err != nil {
		return nil, nil, err
	}
	services, jobs = maps.Clone(p.chosen.images), map[string]string{}
	var missing []string
	for _, image := range plan.GetImages().GetItems() {
		for _, service := range image.GetServices() {
			switch {
			case services[service] != "":
			case image.GetId() == "":
				missing = append(missing, service)
			default:
				services[service] = image.GetId()
			}
		}
		for _, job := range image.GetJobs() {
			if image.GetId() != "" {
				jobs[job] = image.GetId()
			}
		}
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, nil, fmt.Errorf("%w of %s; pull it on the host first", ErrImageMissing, strings.Join(missing, ", "))
	}
	return services, jobs, nil
}

// planProject asks for the plan of req, which names an uploaded project, with
// the variables' values.
func (p *planning) planProject(ctx context.Context, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	req = p.withVariables(req)
	// Dill reads the secret files while it plans, so they are written first, as
	// they are for a local plan.
	if writesSecrets(p.in.Action) {
		if _, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) ([]secretfiles.Requirement, error) {
			return p.writeSecrets(ctx, p.client, p.desc, p.in.Stack, p.in.Host, req.Recipe)
		}); err != nil {
			return nil, err
		}
	}
	return p.planAsk(ctx, p.client, req)
}

// withVariables is a copy of req with the variables' values, which are sent and
// never saved.
func (p *planning) withVariables(req *agentapi.DeployRequest) *agentapi.DeployRequest {
	req = proto.Clone(req).(*agentapi.DeployRequest)
	req.Recipe.Variables = p.in.Variables
	return req
}

// earlierDeploy reads the deploy to go back to and asks the host whether it
// still can.
func (s *Service) earlierDeploy(ctx context.Context, stack store.StackID, host, id string) (r *Record, services, jobs map[string]string, err error) {
	r, err = s.Store.Load(stack, id)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil, &GoBackError{"Brine no longer has that deploy"}
	} else if err != nil {
		return nil, nil, nil, err
	}
	born, err := s.known(stack)
	if err != nil {
		return nil, nil, nil, err
	}
	if r.CreatedAt.Before(born) {
		return nil, nil, nil, &GoBackError{"it was a deploy of a deleted stack of this name"}
	}
	g, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*GoBacks, error) {
		return s.GoBacks(ctx, stack, host)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	services, jobs, err = g.Images(r)
	return r, services, jobs, err
}

func (s *Service) planAsk(ctx context.Context, c agentapi.HostServiceClient, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	return bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*agentapi.DeployPlan, error) {
		return s.plan(ctx, c, req)
	})
}

// plan asks the host for a plan, or returns its refusal.
func (s *Service) plan(ctx context.Context, c agentapi.HostServiceClient, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	answer, err := c.Plan(ctx, &agentapi.PlanRequest{Request: req})
	if err != nil {
		return nil, err
	}
	if ref := answer.GetRefusal(); ref != nil || answer.GetPlan() == nil {
		return nil, &Refused{Refusal: ref}
	}
	return answer.GetPlan(), nil
}

// NeedsRetry reports whether err is Dill refusing job because its last attempt
// has no known exit, the one thing RetryJob is for. Dill gives that no reason of
// its own, so its wording is what says it; any other wording is not a reason to
// offer a retry. The refusal of a job that runs before this one names
// that job, so it does not match.
func NeedsRetry(err error, job string) bool {
	var refused *Refused
	return errors.As(err, &refused) && refused.Reason() == host.ReasonInvalidRequest && job != "" &&
		strings.Contains(refused.Refusal.GetDetail(), "`dill job "+job+" --retry`")
}

// UnknownJob reports whether err is Dill refusing a job the project does not have,
// which it says in words alone.
func UnknownJob(err error) bool {
	var refused *Refused
	return errors.As(err, &refused) && refused.Refusal.GetDetail() == "unknown job"
}

// Fallback is why a stop or down was planned without the project.
type Fallback string

const (
	FallbackSource   Fallback = "source_unreadable"
	FallbackEvaluate Fallback = "project_does_not_evaluate"
	FallbackHeld     Fallback = "agent_source_not_planned"
)

// FallbackError means a stop or down would have run by labels, without the
// project, and nobody was there to review that.
type FallbackError struct{ Fallback Fallback }

func (e *FallbackError) Error() string {
	return "the project could not be used (" + string(e.Fallback) + "), so the request would run by labels; it needs a person to review it"
}

// Unwrap says that nothing was sent.
func (e *FallbackError) Unwrap() error { return NewNotSent(e.Error()) }

// PlanAnswerTimeout bounds each wait in a Plan for an answer: the stack's lock,
// the local checks that read the engine, and each call to the host.
// PlanUploadTimeout bounds the project's upload, which can be large and slow.
//
// The Plan buttons' htmx timeout (25 minutes, in stacks/detail.html) must stay
// above the sum of the phases a Plan can wait through, now 22 minutes: the
// lock, the local checks, Describe, secrets, Plan and the take-over check at 2
// each, and the upload at 10.
var (
	PlanAnswerTimeout = 2 * time.Minute
	PlanUploadTimeout = 10 * time.Minute
)

// Phase is a part of a Plan that can run out of time.
type Phase string

const (
	PhaseStack  Phase = "stack"  // waiting for another request on the stack
	PhaseAnswer Phase = "answer" // waiting for the host or the local engine
	PhaseUpload Phase = "upload" // sending the project to the host
)

// TimeoutError is a Plan that ran out of time in one phase with no answer.
type TimeoutError struct {
	Phase Phase
	Err   error
}

func (e *TimeoutError) Error() string {
	return "the plan's " + string(e.Phase) + " did not finish in time: " + e.Err.Error()
}

func (e *TimeoutError) Unwrap() error { return e.Err }

// bounded runs fn under a deadline of its own. Running out of time with no real
// answer is reported as a TimeoutError in phase, whatever error fn made of it:
// a local check whose engine read hit the deadline may say only that it could
// not read. The error stays wrapped, so a refusal stays one. A refusal from the
// host is its answer and is returned as it is.
func bounded[T any](ctx context.Context, d time.Duration, phase Phase, fn func(context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	v, err := fn(ctx)
	if err == nil {
		return v, nil
	}
	if _, ok := errors.AsType[*Refused](err); ok {
		return v, err
	}
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return v, &TimeoutError{Phase: phase, Err: err}
	}
	return v, err
}
