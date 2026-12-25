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
)

// PlanInput is what a review is made from.
type PlanInput struct {
	Stack      string
	Host       string
	Actor      string
	Entrypoint string
	Variables  map[string]string
	Source     Source
	Timeout    time.Duration
	// Action is up (the default), update, start, stop, restart, down or teardown.
	Action Action
	// Pulled says that every image of an update has been pulled on the host, so
	// the plan and the apply pull nothing.
	Pulled bool
	// PerRunVariable marks the plan of a backup job and names the variable that
	// differs on every run of it.
	PerRunVariable string
	// Transient asks only what a plan would say. Nothing is saved, so a review a
	// person has open stays as it is.
	Transient bool
	// SentOnly has ApplyReviewed return once the request is sent, without its
	// answer.
	SentOnly bool
	// Seen says a person's own press of Plan asks, and the page shows them the
	// answer. It lets them evaluate source that is held: see AgentSourceHeld.
	Seen bool
	// Confirm is the stack name typed to confirm a teardown. Automate passes it
	// to Apply, which checks it; a trigger never has one.
	Confirm string
	// DeleteData asks a teardown to delete the stack's volumes too. Only a
	// person's review sets it, and applying needs the stack's name.
	DeleteData bool
	// Services limits a start, stop or restart to these services, as a
	// container's own buttons do. Dill finds them through the project, so a
	// request with services always sends it and never runs by labels.
	Services []string
	// Job names the job the job action runs. RetryJob lets Dill start it again
	// when its last attempt has no known exit: a person's explicit choice, never
	// set by Brine itself.
	Job      string
	RetryJob bool
	// Rollback asks a deploy or update to put the previous containers back if it
	// fails. A host whose agent does not report it is refused, never sent one
	// without.
	Rollback bool
	// RollbackIfSupported asks for Rollback where the host supports it and for
	// none where it does not: the review page's default, which shows which it
	// got before anything is sent.
	RollbackIfSupported bool
	// Recover is RecoverPrevious or RecoverCurrent for the recover action.
	Recover RecoverChoice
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
	// SkipSnapshots replaces these services without saving them: a person's
	// choice on a review.
	SkipSnapshots []string
	// RemoveSnapshots asks a deploy or update to delete, once it has succeeded,
	// the expired snapshots its plan lists, by the recipe's own remove commands.
	// A host whose agent does not report it is refused, never sent one without.
	RemoveSnapshots bool
	// RemoveSnapshotsIfSupported asks for it where the host supports it and the
	// request can carry it, and for none otherwise: the review page's default
	// and that of an automatic deploy.
	RemoveSnapshotsIfSupported bool
	// RemoveServices asks a deploy or update to remove the containers of
	// services that left the recipe, never their volumes. Only a person's
	// review sets it. Such a request has no rollback, which cannot bring them
	// back.
	RemoveServices bool
	// Recreate asks a deploy to recreate every container, changed or not. Only a
	// person's review sets it.
	Recreate bool
	// RestoreUnrecorded confirms, by ID, snapshots in Restore that no record of
	// this stack saved. Automate passes it to Apply, which checks it.
	RestoreUnrecorded []string
	// RollbackBySetting marks a Rollback that the stack's setting asked for,
	// not a person or a call. Automate drops it for a deploy that replaces a
	// bound file Dill cannot put back, and noRollback is what the record then
	// says.
	RollbackBySetting bool
	noRollback        string
	// base is the earlier deploy a restore or accept runs, and unrecorded the
	// restored snapshots this stack did not save, both found by Plan.
	base       string
	unrecorded []Unrecorded
	// BeforeSend is passed to Apply by Automate, as ApplyInput.BeforeSend.
	BeforeSend func() error
	// WriteSource is passed to Apply by Automate, as ApplyInput.WriteSource.
	WriteSource func() error
	// Check, when set, is asked by Automate about the plan it made. What it
	// refuses is discarded.
	Check func(*Record) error
	// SkipUnchanged makes Automate send nothing when the plan changes nothing.
	SkipUnchanged bool
}

// scoped reports whether the input names services.
func (in PlanInput) scoped() bool { return len(in.Services) > 0 }

// MaxJobName bounds a job name a request can carry.
const MaxJobName = 256

// request builds what is sent. A stop or down may have no recipe: Dill then finds
// the stack's containers by their labels.
func request(in *PlanInput, action Action, snapshot string) *agentapi.DeployRequest {
	req := &agentapi.DeployRequest{Action: protoActions[action], Stack: in.Stack, Services: in.Services}
	req.Pull = pullPolicy(action, in.Pulled)
	req.Rollback = in.Rollback && IsDeploy(action)
	if IsDeploy(action) {
		req.SkipSnapshots, req.Restore, req.RemoveSnapshots = in.SkipSnapshots, in.Restore, in.RemoveSnapshots
		req.Prune, req.ForceRecreate = in.RemoveServices, in.Recreate
	}
	if IsDeploy(action) || action == ActionStart {
		req.AcceptData = in.AcceptData
	}
	req.DeleteVolumes = in.DeleteData && action == ActionTeardown
	if action == ActionRecover {
		req.Recover = protoChoices[in.Recover]
	}
	if action == ActionJob {
		req.JobName, req.RetryJob = in.Job, in.RetryJob
	}
	if snapshot != "" {
		req.Recipe = &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: in.Entrypoint}
	}
	// Dill waits for health on up, start and restart only, and refuses a timeout
	// on the others.
	if in.Timeout > 0 && (IsDeploy(action) || action == ActionStart || action == ActionRestart) {
		req.Timeout = durationpb.New(in.Timeout)
	}
	return req
}

// Plan uploads the project and asks the host for a plan, which becomes a
// reviewed record. It never changes the stack.
func (s *Service) Plan(ctx context.Context, in PlanInput) (_ *Record, err error) {
	audit.NoteTarget(ctx, in.Host, in.Stack, "")
	action, err := normalAction(in.Action)
	if err != nil {
		return nil, err
	}
	if in.scoped() && action != ActionStart && action != ActionStop && action != ActionRestart {
		return nil, ErrServices
	}
	if (action == ActionJob) != (in.Job != "") || (action != ActionJob && in.RetryJob) || len(in.Job) > MaxJobName {
		return nil, ErrJobName
	}
	if _, chosen := protoChoices[in.Recover]; chosen != (action == ActionRecover) || (!chosen && in.Recover != "") {
		return nil, ErrRecoverChoice
	}
	if in.Rollback && !IsDeploy(action) {
		return nil, ErrRollbackAction
	}
	if in.GoBack != "" && (action != ActionUp || !ValidRequestID(in.GoBack)) {
		return nil, &GoBackError{"only a deploy can go back to an earlier one"}
	}
	data := len(in.Restore) + len(in.AcceptData)
	// A request can restore one service and accept another, never both of one:
	// Dill refuses to go on while any of them is left unknown.
	if data > 0 && (action != ActionUp || in.scoped() || in.Rollback || slices.ContainsFunc(in.AcceptData, func(n string) bool { return in.Restore[n] != "" })) {
		return nil, ErrDataRequest
	}
	if len(in.SkipSnapshots) > 0 && !IsDeploy(action) {
		return nil, ErrDataRequest
	}
	if in.RemoveServices {
		if !IsDeploy(action) || in.scoped() || in.Rollback {
			return nil, ErrRemoveServicesRequest
		}
		in.RollbackIfSupported = false
	}
	if in.Recreate && (action != ActionUp || in.scoped() || data > 0) {
		return nil, ErrRecreateRequest
	}
	if in.DeleteData && action != ActionTeardown {
		return nil, ErrDeleteDataRequest
	}
	if (action == ActionTeardown || in.DeleteData || data+len(in.SkipSnapshots)+len(in.RestoreUnrecorded) > 0 || TakeOverVolumes(ctx) != nil) && !auth.OwnerAct(ctx) {
		return nil, ErrOwnerOnly
	}
	// Going back may need what is stored, so it deletes nothing either.
	removable := IsDeploy(action) && data == 0 && in.GoBack == ""
	if in.RemoveSnapshots && !removable {
		return nil, ErrRemovalRequest
	}
	unlock, err := bounded(ctx, PlanAnswerTimeout, PhaseStack, func(ctx context.Context) (func(), error) {
		return s.lockCtx(ctx, in.Stack)
	})
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Before anything of the stack is read.
	readAt := time.Now().UTC()
	born, err := s.known(in.Stack)
	if err != nil {
		return nil, err
	}
	// Asked again under the lock: the name may be a later stack's by now.
	if !auth.MayStack(ctx, in.Stack, born) {
		return nil, ErrStackGone
	}
	if err := s.NotMoving(ctx, in.Stack); err != nil {
		return nil, err
	}
	blocking, err := s.Store.UnresolvedSince(in.Stack, born)
	if err != nil {
		return nil, err
	}
	if blocking != nil {
		return nil, &BlockedError{blocking}
	}
	approval, err := s.approval(in.Stack)
	if err != nil {
		return nil, err
	}
	// Before the host is asked anything. upload asks again, once the files are
	// read.
	if action != ActionRecover && !in.byLabels(ctx, action) {
		if err := s.mayEvaluate(ctx, in); err != nil {
			return nil, err
		}
	}
	planner, byToken, person := auth.Who(ctx)
	if !person {
		planner = AutomaticPlanner
	}
	protected := approval != nil && approval.Required
	// Nothing that restores or accepts has rollback: it restores containers.
	var dataImages map[string]string
	if data > 0 {
		in.RollbackIfSupported = false
		if action, dataImages, err = s.prepareData(ctx, &in, action); err != nil {
			return nil, err
		}
		// A start of accepted data takes the project as it is.
		if action == ActionStart {
			in.Services = slices.Clone(in.AcceptData)
		}
	}
	type described struct {
		client agentapi.HostServiceClient
		desc   *agentapi.DescribeResponse
	}
	d, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (described, error) {
		c, desc, err := s.describe(ctx, in.Host, action)
		return described{c, desc}, err
	})
	if err != nil {
		return nil, err
	}
	client, desc := d.client, d.desc
	// A refusal over unknown data says whose, which no record may.
	defer func() {
		var refused *Refused
		if errors.As(err, &refused) {
			if refused.Reason() == ReasonDataUnknown {
				s.note(ctx, client, in.Stack, in.Host, unknownOf(refused.Refusal.GetDataUnknown()), false)
			}
			refused.Upgrade = upgradeHint(refused.Reason(), desc.GetAgentVersion(), s.BrineVersion)
		}
	}()
	if in.Rollback && !recovers(desc.GetDeploy()) {
		return nil, ErrRollbackUnsupported
	}
	rollbackSupported := IsDeploy(action) && data == 0 && recovers(desc.GetDeploy())
	if err := snapshotPlanError(desc.GetDeploy(), &agentapi.DeployRequest{SkipSnapshots: in.SkipSnapshots, Restore: in.Restore, AcceptData: in.AcceptData, RemoveSnapshots: in.RemoveSnapshots, DeleteVolumes: in.DeleteData}); err != nil {
		return nil, err
	}
	in.Rollback = in.Rollback || (in.RollbackIfSupported && rollbackSupported)
	removalSupported := removable && desc.GetDeploy().GetSnapshotRemoval()
	in.RemoveSnapshots = in.RemoveSnapshots || (in.RemoveSnapshotsIfSupported && removalSupported)
	engine := desc.GetEngine().GetId()

	var (
		upload   *agentapi.UploadProjectResponse
		plan     *agentapi.DeployPlan
		req      *agentapi.DeployRequest
		fallback Fallback
		earlier  *Record
		files    string
	)
	in.Source = in.Source.noting(in.Entrypoint, &files)
	if from := cmp.Or(in.GoBack, in.base); from != "" && action == ActionUp {
		var pinned map[string]string
		var jobs map[string]string
		at := in
		at.GoBack = from
		if earlier, pinned, jobs, err = s.earlier(ctx, at); err != nil {
			if in.GoBack == "" { // nobody asked to go back: a restore needed it
				err = fmt.Errorf("%w: %w", ErrRestoreBase, err)
			}
			return nil, err
		}
		var old agentapi.DeployRequest
		if err := protojson.Unmarshal(earlier.Request, &old); err != nil {
			return nil, ErrUnreadable
		}
		in.Entrypoint = old.GetRecipe().GetEntrypoint()
		upload = &agentapi.UploadProjectResponse{SnapshotId: earlier.SnapshotID, Digest: earlier.ArchiveDigest}
		req = request(&in, action, earlier.SnapshotID)
		maps.Copy(pinned, dataImages)
		req.Images, req.JobImages = pinned, jobs
		if plan, err = s.planProject(ctx, client, desc, in, action, req); err != nil {
			return nil, err
		}
	} else if action == ActionRecover {
		// A recover takes no project: it acts on the containers that are there,
		// whether or not the stack's files can still be read.
		req = request(&in, action, "")
		if plan, err = s.planAsk(ctx, client, req); err != nil {
			return nil, err
		}
	} else if NeedsProject(action) || in.scoped() {
		upload, err = s.planUpload(ctx, client, in)
		if err != nil {
			return nil, err
		}
		req = request(&in, action, upload.GetSnapshotId())
		if len(in.Restore) > 0 { // no earlier deploy gives the images
			if !supportOf(desc).PinnedImages {
				return nil, ErrPinnedUnsupported
			}
			if req.Images, req.JobImages, err = s.currentImages(ctx, client, desc, in, action, req, dataImages); err != nil {
				return nil, err
			}
		}
		if plan, err = s.planProject(ctx, client, desc, in, action, req); err != nil {
			return nil, err
		}
	} else {
		// Stop and down use the project when it can be read and evaluated, and
		// otherwise find the stack's containers by their labels. The review says
		// which, so nobody confirms one thinking it is the other.
		upload, req, plan, fallback, err = s.planRemoval(ctx, client, in, action)
		if err != nil {
			return nil, err
		}
	}
	// A deploy of the current source covers every service, so what it does not
	// name is not unknown. Any other plan may leave one out.
	if IsDeploy(action) && !in.scoped() {
		s.note(ctx, client, in.Stack, in.Host, unknownOf(plan.GetDataUnknown()), data == 0 && in.GoBack == "")
	}
	var found onHost
	foreign := false
	// A job makes containers as a deploy does, so on a stack Brine never
	// deployed it is confirmed as a first deploy is.
	if IsDeploy(action) || action == ActionJob {
		if found, err = bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (onHost, error) {
			return s.takeOver(ctx, client, in, born, plan)
		}); err != nil {
			return nil, err
		}
	} else if in.Host == LocalHost {
		found.containers = stackOnHost(ctx, client, in.Stack)
		// A local stack is Brine's own: the dill program stops and takes it down
		// without asking who deployed it, and the review still lists exactly the
		// containers it acts on.
		foreign = false
	} else if deployed, err := s.Store.Deployed(in.Stack, in.Host, born); err != nil {
		return nil, err
	} else {
		foreign = !deployed
	}
	id, err := NewRequestID()
	if err != nil {
		return nil, err
	}
	digest := ""
	var digests map[string]string
	if req.GetRecipe() != nil {
		if digest, err = s.Store.Digest(in.Variables); err != nil {
			return nil, err
		}
		digests = map[string]string{}
		for name, value := range in.Variables {
			if digests[name], err = s.Store.Digest(map[string]string{name: value}); err != nil {
				return nil, err
			}
		}
	}
	bindings, err := s.bindings(in.Stack)
	if err != nil {
		return nil, err
	}
	logins, err := s.planLogins(in.Host, supportOf(desc), plan)
	if err != nil {
		return nil, err
	}
	// Read after the files were, so that whoever changed what was sent is not
	// missed.
	var changedBy []string
	if s.Changers != nil {
		if changedBy, err = s.Changers(in.Stack); err != nil {
			return nil, fmt.Errorf("%w: %w", errApprovalUnread, err)
		}
	}
	// Read after the files were, like who changed them. What is not known counts
	// as an agent's.
	agentSource := s.AgentSourceHeld(in.Stack) != nil
	reqJSON, err := protojson.Marshal(req)
	if err != nil {
		return nil, err
	}
	planJSON, err := protojson.Marshal(plan)
	if err != nil {
		return nil, err
	}
	// The job this deploy would let run with nobody asked, as the review names
	// it. One that cannot be read is none, and no approval is then given.
	var backupJob string
	if s.BackupJob != nil && IsDeploy(action) {
		if backupJob, err = s.BackupJob(ctx, in.Stack); err != nil {
			backupJob = ""
		}
	}
	rec := &Record{
		RequestID: id, Stack: in.Stack, Host: in.Host, EngineID: engine,
		CreatedAt: time.Now().UTC(), Actor: in.Actor, PlannedBy: planner, ByToken: person && byToken, BackupJob: backupJob, ChangedBy: changedBy, AgentSource: agentSource, ReadAt: readAt, BindingsRevision: bindings, Action: action, Fallback: fallback,
		Source: in.Source.Kind, Revision: in.Source.Revision,
		Request: reqJSON, VariablesDigest: digest, VariableDigests: digests, Plan: planJSON,
		StackOnHost: found.containers, TakeOver: found.needsTakeOver(), TakeOverResources: found.resources, TakeOverContainers: found.others && found.needsTakeOver(), TakeOverVolumes: found.volumes, OtherVolumes: found.other, VolumesUnknown: found.volumesUnknown,
		NotDeployedByBrine: foreign, State: StateReviewed,
		RollbackSupported: rollbackSupported, RemovalSupported: removalSupported,
		RootlessPodman:      desc.GetEngine().GetKind() == agentapi.EngineKind_ENGINE_KIND_PODMAN && desc.GetEngine().GetRootless(),
		DeleteDataSupported: action == ActionTeardown && desc.GetDeploy().GetDeleteVolumes(),
		Unrecorded:          in.unrecorded,
		NoRollback:          in.noRollback,
	}
	for _, l := range logins {
		rec.SavedLogins = append(rec.SavedLogins, l.GetRegistry())
	}
	if earlier != nil {
		// The source is the earlier deploy's, not the workspace or checkout now.
		rec.Source, rec.Revision = earlier.Source, earlier.Revision
		rec.SnapshotID, rec.ArchiveDigest, rec.FilesDigest = earlier.SnapshotID, earlier.ArchiveDigest, earlier.FilesDigest
		// Of a deploy that went back itself, when the version first ran.
		from := earlier.CreatedAt
		if earlier.GoBackFrom != nil {
			from = *earlier.GoBackFrom
		}
		if in.GoBack != "" {
			rec.GoBack, rec.GoBackFrom = earlier.RequestID, &from
		}
		if data > 0 {
			rec.Base = earlier.RequestID
		}
	} else if upload != nil {
		rec.SnapshotID, rec.ArchiveDigest, rec.FilesDigest = upload.GetSnapshotId(), upload.GetDigest(), files
	} else {
		rec.Source, rec.Revision = "", ""
	}
	if !in.Transient {
		rec.Versions = imageVersions(ctx, client, plan)
	}
	noteRecord(ctx, rec)
	if in.Transient {
		return rec, nil
	}
	// An older review that was never sent is replaced by this one. Where a
	// second person is needed, a plan that waits for one is replaced only by
	// another such plan, and not by a backup's. Another person's stays until
	// it expires or someone who was shown whose it is discards it.
	old, err := s.Store.List(in.Stack)
	if err != nil {
		return nil, err
	}
	replaces := rec.NeedsSecondPerson() && in.PerRunVariable == ""
	// One plan waits for each thing to deploy, so that a trigger or a poll that
	// asks again does not start its seven days again.
	if protected && !person && replaces {
		for _, o := range old {
			if o.State == StateReviewed && samePlan(o, rec) {
				return o, nil
			}
		}
	}
	if err := s.Store.Save(rec); err != nil {
		return nil, err
	}
	for _, o := range old {
		theirs := o.PlannedBy != rec.PlannedBy && o.PlannedBy != AutomaticPlanner && !o.Expired(time.Now())
		if o.State == StateReviewed && (!protected || !o.NeedsSecondPerson() || (replaces && !theirs)) {
			_ = s.Store.Delete(o)
		}
	}
	return rec, nil
}

// currentImages are the images a restore with no earlier deploy runs: of each
// restored service its snapshot's, and of every other service and job the one
// the host has for the current project now. A plan of req without the restore
// names them. A service whose image is not on the host is named, not pulled.
func (s *Service) currentImages(ctx context.Context, client agentapi.HostServiceClient, desc *agentapi.DescribeResponse, in PlanInput, action Action, req *agentapi.DeployRequest, restored map[string]string) (services, jobs map[string]string, err error) {
	probe := proto.Clone(req).(*agentapi.DeployRequest)
	probe.Restore = nil
	plan, err := s.planProject(ctx, client, desc, in, action, probe)
	if err != nil {
		return nil, nil, err
	}
	services, jobs = maps.Clone(restored), map[string]string{}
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
func (s *Service) planProject(ctx context.Context, client agentapi.HostServiceClient, desc *agentapi.DescribeResponse, in PlanInput, action Action, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	withVars := proto.Clone(req).(*agentapi.DeployRequest)
	withVars.Recipe.Variables = in.Variables
	// Dill reads the secret files while it plans, so they are written first, as
	// they are for a local plan.
	if writesSecrets(action) {
		if _, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) ([]secretfiles.Requirement, error) {
			return s.writeSecrets(ctx, client, desc, in.Stack, in.Host, withVars.Recipe)
		}); err != nil {
			return nil, err
		}
	}
	return s.planAsk(ctx, client, withVars)
}

// earlier reads the deploy to go back to and asks the host whether it still can.
func (s *Service) earlier(ctx context.Context, in PlanInput) (r *Record, services, jobs map[string]string, err error) {
	r, err = s.Store.Load(in.Stack, in.GoBack)
	if errors.Is(err, ErrNotFound) {
		return nil, nil, nil, &GoBackError{"Brine no longer has that deploy"}
	} else if err != nil {
		return nil, nil, nil, err
	}
	born, err := s.known(in.Stack)
	if err != nil {
		return nil, nil, nil, err
	}
	if r.CreatedAt.Before(born) {
		return nil, nil, nil, &GoBackError{"it was a deploy of a deleted stack of this name"}
	}
	g, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*GoBacks, error) {
		return s.GoBacks(ctx, in.Stack, in.Host)
	})
	if err != nil {
		return nil, nil, nil, err
	}
	services, jobs, err = g.Images(r)
	return r, services, jobs, err
}

// planRemoval plans a stop or down with the project, falling back to the stack's
// labels when the files are held or cannot be read, or the host cannot evaluate
// them. Any other refusal is the host's answer and is returned as it is.
func (s *Service) planRemoval(ctx context.Context, c agentapi.HostServiceClient, in PlanInput, action Action) (*agentapi.UploadProjectResponse, *agentapi.DeployRequest, *agentapi.DeployPlan, Fallback, error) {
	bare := request(&in, action, "")
	fallback := FallbackSource
	if in.Source.Archive != nil {
		if upload, err := s.planUpload(ctx, c, in); err == nil {
			req := request(&in, action, upload.GetSnapshotId())
			withVars := proto.Clone(req).(*agentapi.DeployRequest)
			withVars.Recipe.Variables = in.Variables
			plan, err := s.planAsk(ctx, c, withVars)
			if err == nil {
				return upload, req, plan, "", nil
			}
			if why := ReasonOf(err).Base(); why != host.ReasonInvalidConfig && why != host.ReasonEvaluationFailed {
				return nil, nil, nil, "", err
			}
			fallback = FallbackEvaluate
		} else if se := (*SourceError)(nil); !errors.As(err, &se) {
			// The host refused or dropped the upload. That is its answer, not a
			// project Brine could not read.
			return nil, nil, nil, "", err
		} else if isHeld(err) {
			fallback = FallbackHeld
		}
	}
	plan, err := s.planAsk(ctx, c, bare)
	if err != nil {
		return nil, nil, nil, "", err
	}
	return nil, bare, plan, fallback, nil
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
// has no known exit, the one thing RetryJob is for. Dill v0.29.0 gives that no
// reason of its own, so its wording is what says it; any other wording is not a
// reason to offer a retry. The refusal of a job that runs before this one names
// that job, so it does not match.
func NeedsRetry(err error, job string) bool {
	var refused *Refused
	return errors.As(err, &refused) && refused.Reason() == host.ReasonInvalidRequest && job != "" &&
		strings.Contains(refused.Refusal.GetDetail(), "`dill job "+job+" --retry`")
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
	var refused *Refused
	if errors.As(err, &refused) {
		return v, err
	}
	if errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return v, &TimeoutError{Phase: phase, Err: err}
	}
	return v, err
}
