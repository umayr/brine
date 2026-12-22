package hostdeploy

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
)

// DeployAPI is the only host.Info API version Brine has been tested with.
const DeployAPI = "dill.host/1"

const (
	chunkSize = 256 << 10
	// readBound limits how long Brine reads one Apply stream. The operation
	// itself is bounded by Dill; when the bound passes, Status tells the rest.
	readBound = 2 * time.Hour
)

// Errors that the pages show in their own words.
var (
	ErrNotDeployable = errors.New("this host cannot deploy right now")
	// ErrNotReady is ErrNotDeployable where asking again can be answered
	// otherwise: the agent may deploy, and has not said yet what it can. It
	// has just started, or its engine did not answer in time.
	ErrNotReady = fmt.Errorf("%w: it is not ready yet", ErrNotDeployable)
	// ErrHostBusy is an upload refused because the agent takes only two at once.
	ErrHostBusy      = errors.New("the host is busy with other uploads; try again")
	ErrEngineChanged = errors.New("the host's engine is not the one that was reviewed")
	ErrVariables     = errors.New("the variables changed since the review")
	// ErrNotDeployedByBrine refuses an unattended down or teardown of a stack
	// Brine never deployed to the host: a stack's name can match containers
	// someone brought up by hand, and both remove them, so a person reads the
	// review first.
	ErrNotDeployedByBrine = errors.New("this stack was not deployed by Brine; removing it needs a person to review it")
	ErrNeedsTakeOver      = errors.New("this stack was not deployed by Brine; confirm taking it over")
	ErrTakeOverLabel      = errors.New("the running containers use Dill's secret broker or secret-enabled labels; taking them over is not supported")
	ErrNotReviewed        = errors.New("the request was already sent or no longer exists")
	// ErrBrokerRemoval refuses the acknowledgement of Dill's secret broker
	// labels on anything but a person's review of a whole-stack stop, down or
	// teardown.
	ErrBrokerRemoval = errors.New("only a person's reviewed stop, down or teardown of a whole stack can acknowledge the secret broker's labels")
	// ErrNotLabelled refuses that acknowledgement for a stack that has nothing
	// to acknowledge, so it cannot be used to loosen an ordinary request.
	ErrNotLabelled = errors.New("no container of this stack carries Dill's secret broker or secret-enabled labels, so there is nothing to acknowledge")
	// ErrActionUnavailable means the host does not list the action, so Brine does not offer it.
	ErrActionUnavailable = errors.New("this host does not offer that action")
	// ErrConfirmStack refuses a teardown whose typed stack name is not the
	// stack's exact name. It is checked here, on the server, for every caller.
	ErrConfirmStack = errors.New("a teardown, or a removal that acknowledges the secret broker's labels, needs the stack's exact name typed to confirm it")
	// ErrServices refuses services on an action that takes the whole stack.
	ErrServices = errors.New("only start, stop and restart can be limited to services")
	// ErrStackGone refuses a plan or an apply of a stack Brine no longer has.
	ErrStackGone = errors.New("the stack is no longer in Brine")
	// ErrJobName refuses a job without a name, or a job name or retry on another
	// action.
	ErrJobName = errors.New("running a job needs the job's name, which no other action takes")
)

// Actions Brine can ask a host to run. Up is the default.
const (
	ActionUp       = "up"
	ActionUpdate   = "update" // an up of freshly pulled images
	ActionStart    = "start"
	ActionStop     = "stop"
	ActionRestart  = "restart"
	ActionDown     = "down"
	ActionTeardown = "teardown"
	// ActionJob runs one job of the stack, and the jobs it says run before it.
	ActionJob = "job"
)

var protoActions = map[string]agentapi.DeployAction{
	ActionUp:       agentapi.DeployAction_DEPLOY_ACTION_UP,
	ActionUpdate:   agentapi.DeployAction_DEPLOY_ACTION_UP,
	ActionStart:    agentapi.DeployAction_DEPLOY_ACTION_START,
	ActionStop:     agentapi.DeployAction_DEPLOY_ACTION_STOP,
	ActionRestart:  agentapi.DeployAction_DEPLOY_ACTION_RESTART,
	ActionDown:     agentapi.DeployAction_DEPLOY_ACTION_DOWN,
	ActionTeardown: agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN,
	ActionJob:      agentapi.DeployAction_DEPLOY_ACTION_JOB,
	ActionRecover:  agentapi.DeployAction_DEPLOY_ACTION_RECOVER,
}

// offeredActions is the order the actions are offered in.
var offeredActions = []string{ActionUp, ActionUpdate, ActionStart, ActionStop, ActionRestart, ActionDown, ActionTeardown, ActionJob, ActionRecover}

// IsDeploy reports whether the action deploys the project: up, or an update.
// Both are Dill's up, so they need the same files, checks and review, and a
// success of either is a deploy. Empty is up.
func IsDeploy(action string) bool {
	return action == "" || action == ActionUp || action == ActionUpdate
}

// pullPolicy is the policy a request for the action carries. Only an update
// overrides the project's own: never once Brine has pulled the images, so that
// what is applied is what was reviewed, else always, which pulls as it applies.
func pullPolicy(action string, pulled bool) agentapi.PullPolicy {
	switch {
	case action != ActionUpdate:
		return agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED
	case pulled:
		return agentapi.PullPolicy_PULL_POLICY_NEVER
	}
	return agentapi.PullPolicy_PULL_POLICY_ALWAYS
}

// NeedsProject reports whether an action needs the stack's project. Dill runs
// only a stop or down without one, by the stack's labels, so these are refused
// when the project cannot be read, and they are the actions the engine check
// and the retired broker's protection gate, as they are for the dill program.
func NeedsProject(action string) bool {
	switch action {
	case "", ActionUp, ActionUpdate, ActionStart, ActionRestart, ActionTeardown, ActionJob:
		return true
	}
	return false
}

// writesSecrets reports whether the stack's secret files are written before
// the action, as the dill program prepares them before up, start and restart. A
// job's containers read them too.
func writesSecrets(action string) bool {
	return IsDeploy(action) || action == ActionStart || action == ActionRestart || action == ActionJob
}

// KnownAction reports whether Brine can ask a host for the action. Empty is up.
func KnownAction(a string) bool {
	_, err := normalAction(a)
	return err == nil
}

func normalAction(a string) (string, error) {
	if a == "" {
		return ActionUp, nil
	}
	if _, ok := protoActions[a]; !ok {
		return "", ErrActionUnavailable
	}
	return a, nil
}

// BlockedError says an earlier request on the stack is unresolved.
type BlockedError struct{ Record *Record }

func (e *BlockedError) Error() string {
	return "an earlier deploy request (" + e.Record.RequestID + ") is not resolved"
}

// Refused is Dill's refusal, as a value.
type Refused struct {
	Refusal *agentapi.Refusal
	// Labelled names, for a broker_managed refusal, each container of the
	// stack that carries Dill's secret broker or secret-enabled labels and
	// those labels, as the host listed them: "web-1 (dill.secret-enabled)".
	// Never a label's value.
	Labelled []string
	// Upgrade says, when the recipe was refused by an agent of an older
	// release than this Brine, that upgrading it may be what is needed.
	Upgrade string
}

// upgradeHint is Refused.Upgrade for a refusal to read the recipe.
func upgradeHint(reason, agent, brine string) string {
	if reason != "invalid_config" && reason != "evaluation_failed" || !hosts.OlderRelease(agent, brine) {
		return ""
	}
	return "This host's agent runs Brine " + agent + ", older than this Brine (" + brine + "), and may not know everything in the recipe: upgrade the agent"
}

func (e *Refused) Error() string {
	if e.Refusal.GetReason() == "" {
		return "the host refused the request"
	}
	return "the host refused the request: " + e.Refusal.GetReason()
}

// LocalHost is the host ID of Brine's own agent, which deploys the stacks that
// run on this machine. Paired hosts have hexadecimal IDs, so it never names
// one, and it stays fixed: records and secret bindings are keyed by it.
const LocalHost = "local"

// Directory reaches paired hosts, and Brine's own agent as LocalHost.
type Directory interface {
	Client(id string) (agentapi.HostServiceClient, error)
}

// Service runs deploys. One Brine process owns it.
type Service struct {
	Dir     Directory
	Store   *Store
	Secrets *secretfiles.Manager
	// BrineVersion is this Brine's release, to say when an agent is older.
	// Set at startup.
	BrineVersion string
	// LocalGate, when set, admits an action that uses the project (deploy,
	// start, restart, teardown) on a stack of Brine's own host. It is the gate
	// the dill program had: a stack with a retired strict-secret record, a
	// container with Dill's secret-enabled label, or containers whose secret
	// history is unknown is not deployed. Stop and down are not gated, as
	// there.
	// Set at startup.
	LocalGate func(ctx context.Context, stack string) error
	// Quarantine refuses every action on a stack of Brine's own host while a
	// process quarantine record that the dill program left before the upgrade
	// names it. An error reading the records refuses too: it is never taken for
	// no record. Set at startup; while it is nil, every local action is refused
	// with ErrNoQuarantine.
	Quarantine func(stack string) error
	// Known, when set, answers when the stack Brine has now was made, and errors
	// for one it no longer has. Plan and Apply ask it under the stack's lock, so a
	// delete that holds the lock (Hold) cannot be followed by a request for the
	// stack it removed. Records outlive a deleted stack; one made before this
	// stack was is another stack's and earns this one no trust. Set at startup.
	Known func(stack string) (time.Time, error)
	// Journal, when set, hears each request Apply sends. Set at startup.
	Journal Journal
	// Variables are read again at Apply, never stored.

	mu    sync.Mutex
	locks map[string]chan struct{}
	runs  map[string]*Run
}

// New returns a Service.
func New(dir Directory, st *Store, secrets *secretfiles.Manager) *Service {
	return &Service{Dir: dir, Store: st, Secrets: secrets, locks: map[string]chan struct{}{}, runs: map[string]*Run{}}
}

// busy reports whether the stack's lock is held, without waiting for it or
// keeping it.
func (s *Service) busy(stack string) bool {
	s.mu.Lock()
	l := s.locks[stack]
	s.mu.Unlock()
	if l == nil {
		return false
	}
	select {
	case l <- struct{}{}:
		<-l
		return false
	default:
		return true
	}
}

func (s *Service) lock(stack string) func() {
	unlock, _ := s.lockCtx(context.Background(), stack)
	return unlock
}

// Hold takes the stack's lock, under which every request is planned and saved
// as sending, so that while it is held none starts. The caller releases it.
func (s *Service) Hold(ctx context.Context, stack string) (func(), error) {
	return s.lockCtx(ctx, stack)
}

func (s *Service) known(stack string) (born time.Time, err error) {
	if s.Known == nil {
		return born, nil
	}
	if born, err = s.Known(stack); err != nil {
		return born, ErrStackGone
	}
	return born, nil
}

// lockCtx takes the stack's lock, or gives up when ctx ends: a Plan behind
// one held by a hung engine ends at its own deadline rather than never.
func (s *Service) lockCtx(ctx context.Context, stack string) (func(), error) {
	s.mu.Lock()
	l := s.locks[stack]
	if l == nil {
		l = make(chan struct{}, 1)
		s.locks[stack] = l
	}
	s.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Source is the project to deploy.
type Source struct {
	Kind     string // "workspace" or "git"
	Revision string
	// Archive returns the tar of the project. It is called once.
	Archive func() (io.ReadCloser, error)
	// Verify, when set, is asked after the archive is read whether Revision
	// still names those files. If it does not, the record keeps no revision:
	// a deployed revision is never guessed.
	Verify func() bool
}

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
	Action string
	// Pulled says that every image of an update has been pulled on the host, so
	// the plan and the apply pull nothing.
	Pulled bool
	// Transient asks only what a plan would say. Nothing is saved, so a review a
	// person has open stays as it is.
	Transient bool
	// Confirm is the stack name typed to confirm a teardown. Automate passes it
	// to Apply, which checks it; a trigger never has one.
	Confirm string
	// Services limits a start, stop or restart to these services, as a
	// container's own buttons do. Dill finds them through the project, so a
	// request with services always sends it and never runs by labels.
	Services []string
	// AllowBrokerRemoval asks Dill to stop, take down or tear down a stack whose
	// containers carry its secret broker or secret-enabled labels, which it
	// refuses otherwise. It is set only by a person's review on the pages,
	// never by Automate, and is sent inside the reviewed request, so the plan's
	// digest binds it. Brine does not clean up the broker's registrations or any
	// secret store.
	AllowBrokerRemoval bool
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
	Recover string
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
	// RestoreUnrecorded confirms, by ID, snapshots in Restore that no record of
	// this stack saved. Automate passes it to Apply, which checks it.
	RestoreUnrecorded []string
	// base is the earlier deploy a restore or accept runs, and unrecorded the
	// restored snapshots this stack did not save, both found by Plan.
	base       string
	unrecorded []Unrecorded
	// BeforeSend is passed to Apply by Automate, as ApplyInput.BeforeSend.
	BeforeSend func() error
	// brokerMigration lets AllowBrokerRemoval through on a stack the retired
	// secret broker protects. Only RemoveForBroker sets it.
	brokerMigration bool
}

// removes reports whether the action takes containers away or stops them: the
// actions the acknowledgement of the broker's labels can apply to.
func removes(action string) bool {
	return action == ActionStop || action == ActionDown || action == ActionTeardown
}

// scoped reports whether the input names services.
func (in PlanInput) scoped() bool { return len(in.Services) > 0 }

// describe reports what the host can do, or why it cannot. Dill at an older
// version does not list its actions and applies up only; a list, once Dill gives
// one, is what the host offers.
func (s *Service) describe(ctx context.Context, host, action string) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, nil, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return nil, nil, err
	}
	info := d.GetDeploy()
	if info == nil || info.GetApi() != DeployAPI || d.GetEngine().GetId() == "" {
		return nil, nil, notDeployable(d)
	}
	if !offers(info, action) {
		if IsDeploy(action) {
			return nil, nil, ErrNotDeployable
		}
		return nil, nil, ErrActionUnavailable
	}
	return c, d, nil
}

// notDeployable is why an agent that did not offer deploying does not.
func notDeployable(d *agentapi.DescribeResponse) error {
	if d.GetAccess() == agentapi.Access_ACCESS_DEPLOY && (d.GetDeploy() == nil || d.GetEngine().GetId() == "") {
		return ErrNotReady
	}
	return ErrNotDeployable
}

func offers(info *agentapi.DeployInfo, action string) bool {
	if action == ActionUpdate {
		action = ActionUp // the host lists Dill's actions
	}
	if len(info.GetActions()) == 0 {
		return action == ActionUp
	}
	for _, a := range info.GetActions() {
		if a == action {
			return true
		}
	}
	return false
}

// Actions returns the actions the host offers, or an error when it cannot be
// asked or cannot deploy. Only these are offered to a person or a trigger.
func (s *Service) Actions(ctx context.Context, host string) ([]string, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return nil, err
	}
	info := d.GetDeploy()
	if info == nil || info.GetApi() != DeployAPI || d.GetEngine().GetId() == "" {
		return nil, notDeployable(d)
	}
	var out []string
	for _, a := range offeredActions {
		if offers(info, a) {
			out = append(out, a)
		}
	}
	return out, nil
}

// Support is what a host's agent reports besides its actions. What it does not
// report is never offered or sent to it.
type Support struct {
	// PlanImages says its plan lists the images, which an update reads.
	PlanImages bool
	// PinnedImages says an up takes recorded image IDs, to go back with.
	PinnedImages bool
	// PullPlatform says a pull can ask for a platform.
	PullPlatform bool
	// SnapshotRemoval says an up can delete expired snapshots.
	SnapshotRemoval bool
}

// Supports asks the host what its agent supports.
func (s *Service) Supports(ctx context.Context, host string) (Support, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return Support{}, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return Support{}, err
	}
	return supportOf(d), nil
}

func supportOf(d *agentapi.DescribeResponse) Support {
	return Support{
		PlanImages:      d.GetDeploy().GetPlanImages(),
		PinnedImages:    d.GetDeploy().GetPinnedImages(),
		PullPlatform:    slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_PULL_PLATFORM),
		SnapshotRemoval: d.GetDeploy().GetSnapshotRemoval(),
	}
}

// pinned reports whether the request names the images to run.
func pinned(req *agentapi.DeployRequest) bool {
	return len(req.GetImages())+len(req.GetJobImages()) > 0
}

// request builds what is sent. A stop or down may have no recipe: Dill then finds
// the stack's containers by their labels.
func request(in *PlanInput, action, snapshot string) *agentapi.DeployRequest {
	req := &agentapi.DeployRequest{Action: protoActions[action], Stack: in.Stack, Services: in.Services}
	req.AllowBrokerRemoval = in.AllowBrokerRemoval && removes(action)
	req.Pull = pullPolicy(action, in.Pulled)
	req.Rollback = in.Rollback && IsDeploy(action)
	if IsDeploy(action) {
		req.SkipSnapshots, req.Restore, req.RemoveSnapshots = in.SkipSnapshots, in.Restore, in.RemoveSnapshots
	}
	if IsDeploy(action) || action == ActionStart {
		req.AcceptData = in.AcceptData
	}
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
	// Going back may need what is stored, so it deletes nothing either.
	removable := IsDeploy(action) && data == 0 && in.GoBack == ""
	if in.RemoveSnapshots && !removable {
		return nil, ErrRemovalRequest
	}
	// RemoveForBroker's probe and PreviewBrokerRemoval are the only transient
	// plans that carry it: they are never saved or sent.
	if in.AllowBrokerRemoval && (!removes(action) || in.scoped() || (in.Transient && !in.brokerMigration)) {
		return nil, ErrBrokerRemoval
	}
	unlock, err := bounded(ctx, PlanAnswerTimeout, PhaseStack, func(ctx context.Context) (func(), error) {
		return s.lockCtx(ctx, in.Stack)
	})
	if err != nil {
		return nil, err
	}
	defer unlock()
	born, err := s.known(in.Stack)
	if err != nil {
		return nil, err
	}
	blocking, err := s.Store.Unresolved(in.Stack)
	if err != nil {
		return nil, err
	}
	if blocking != nil {
		return nil, &BlockedError{blocking}
	}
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
	// A stack that uses the broker never deploys to a host, so the actions that
	// use the project say so, as the dill program's gate refuses them; stopping
	// or removing what is there is not blocked by it. The protected-state
	// classification stays on those actions for the same reason: a stop or down
	// changes no local state, no secret file is written and nothing is settled,
	// so there is nothing for it to protect there.
	// The acknowledgement is one more way to take containers away, so the
	// classification applies to it on every action. The down that migrating or
	// removing a protected stack makes (RemoveForBroker) is let past a stack
	// that is protected, never past state that cannot be read.
	if s.Secrets != nil && (NeedsProject(action) || in.AllowBrokerRemoval) {
		if protected, err := s.Secrets.IsProtected(in.Stack); err != nil {
			return nil, err
		} else if protected && !in.brokerMigration {
			return nil, ErrBroker
		}
	}
	// The acknowledgement skips the legacy gate for this one removal and for
	// nothing else: the record and the labels still refuse an up, start or
	// restart afterwards.
	overridden, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (bool, error) {
		return s.admitLocal(ctx, in.Stack, in.Host, action, in.Actor, in.AllowBrokerRemoval)
	})
	if err != nil {
		return nil, err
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
			if refused.Refusal.GetReason() == ReasonDataUnknown {
				s.note(ctx, client, in.Stack, in.Host, unknownOf(refused.Refusal.GetDataUnknown()), false)
			}
			refused.Upgrade = upgradeHint(refused.Refusal.GetReason(), desc.GetAgentVersion(), s.BrineVersion)
		}
	}()
	if in.Rollback && !recovers(desc.GetDeploy()) {
		return nil, ErrRollbackUnsupported
	}
	rollbackSupported := IsDeploy(action) && data == 0 && recovers(desc.GetDeploy())
	if err := snapshotPlanError(desc.GetDeploy(), &agentapi.DeployRequest{SkipSnapshots: in.SkipSnapshots, Restore: in.Restore, AcceptData: in.AcceptData, RemoveSnapshots: in.RemoveSnapshots}); err != nil {
		return nil, err
	}
	in.Rollback = in.Rollback || (in.RollbackIfSupported && rollbackSupported)
	removalSupported := removable && desc.GetDeploy().GetSnapshotRemoval()
	in.RemoveSnapshots = in.RemoveSnapshots || (in.RemoveSnapshotsIfSupported && removalSupported)
	if in.AllowBrokerRemoval {
		labelled, err := bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) ([]string, error) {
			return listLabelled(ctx, client, in.Stack)
		})
		if err != nil {
			return nil, fmt.Errorf("the host could not be asked which containers this stack has: %w", err)
		}
		if len(labelled) == 0 {
			return nil, ErrNotLabelled
		}
		if overridden && !in.Transient { // a preview or probe overrides nothing
			noteOverride(in.Stack, action, in.Actor)
		}
	}
	engine := desc.GetEngine().GetId()

	var (
		upload   *agentapi.UploadProjectResponse
		plan     *agentapi.DeployPlan
		req      *agentapi.DeployRequest
		fallback string
		earlier  *Record
	)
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
	reqJSON, err := protojson.Marshal(req)
	if err != nil {
		return nil, err
	}
	planJSON, err := protojson.Marshal(plan)
	if err != nil {
		return nil, err
	}
	rec := &Record{
		RequestID: id, Stack: in.Stack, Host: in.Host, EngineID: engine,
		CreatedAt: time.Now().UTC(), Actor: in.Actor, Action: action, Fallback: fallback,
		Source: in.Source.Kind, Revision: in.Source.Revision,
		Request: reqJSON, VariablesDigest: digest, VariableDigests: digests, Plan: planJSON,
		StackOnHost: found.containers, TakeOver: found.needsTakeOver(), TakeOverResources: found.resources, TakeOverContainers: found.others && found.needsTakeOver(), TakeOverVolumes: found.volumes, OtherVolumes: found.other, VolumesUnknown: found.volumesUnknown,
		NotDeployedByBrine: foreign, State: StateReviewed,
		RollbackSupported: rollbackSupported, RemovalSupported: removalSupported,
		Unrecorded: in.unrecorded,
	}
	if earlier != nil {
		// The source is the earlier deploy's, not the workspace or checkout now.
		rec.Source, rec.Revision = earlier.Source, earlier.Revision
		rec.SnapshotID, rec.ArchiveDigest = earlier.SnapshotID, earlier.ArchiveDigest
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
		rec.SnapshotID, rec.ArchiveDigest = upload.GetSnapshotId(), upload.GetDigest()
		if rec.Revision != "" && in.Source.Verify != nil && !in.Source.Verify() {
			rec.Revision = ""
		}
	} else {
		rec.Source, rec.Revision = "", ""
	}
	noteRecord(ctx, rec)
	if in.Transient {
		return rec, nil
	}
	// An older review that was never sent is replaced by this one.
	old, err := s.Store.List(in.Stack)
	if err != nil {
		return nil, err
	}
	if err := s.Store.Save(rec); err != nil {
		return nil, err
	}
	for _, o := range old {
		if o.State == StateReviewed {
			_ = s.Store.Delete(o)
		}
	}
	return rec, nil
}

// currentImages are the images a restore with no earlier deploy runs: of each
// restored service its snapshot's, and of every other service and job the one
// the host has for the current project now. A plan of req without the restore
// names them. A service whose image is not on the host is named, not pulled.
func (s *Service) currentImages(ctx context.Context, client agentapi.HostServiceClient, desc *agentapi.DescribeResponse, in PlanInput, action string, req *agentapi.DeployRequest, restored map[string]string) (services, jobs map[string]string, err error) {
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
func (s *Service) planProject(ctx context.Context, client agentapi.HostServiceClient, desc *agentapi.DescribeResponse, in PlanInput, action string, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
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

// plan asks the host for a plan, or returns its refusal.
func (s *Service) plan(ctx context.Context, c agentapi.HostServiceClient, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	answer, err := c.Plan(ctx, &agentapi.PlanRequest{Request: req})
	if err != nil {
		return nil, err
	}
	if ref := answer.GetRefusal(); ref != nil || answer.GetPlan() == nil {
		refused := &Refused{Refusal: ref}
		if ref.GetReason() == ReasonBrokerManaged {
			refused.Labelled = labelledContainers(ctx, c, req.GetStack())
		}
		return nil, refused
	}
	return answer.GetPlan(), nil
}

// ErrLegacySecret is LocalGate's refusal, in the pages' words.
var ErrLegacySecret = errors.New("this stack has a retired strict-secret record, or containers whose secret history is unknown or secret-enabled, so Brine does not deploy, start, restart or tear it down")

// ErrNoQuarantine refuses a local action when the process quarantine was never
// wired: a missing check must not admit one.
var ErrNoQuarantine = errors.New("Brine's process quarantine is not configured, so Brine does not plan or run anything on this machine")

// ErrQuarantined is the process quarantine's refusal, in the pages' words.
var ErrQuarantined = errors.New("a process quarantine record that the dill program left before the upgrade names this stack, so Brine does not plan or run anything on it until the record is recovered offline (see docs/process-quarantine.md)")

// admitLocal applies, on Brine's own host, the process quarantine to every
// action and LocalGate to an action that uses the project, or is a recover. The page gets the
// refusal's sentence only; the cause, which can name a path in the data
// directory, goes to the log. A broker removal gets past no quarantine.
func (s *Service) admitLocal(ctx context.Context, stack, host, action, actor string, brokerRemoval bool) (overridden bool, err error) {
	return s.admitLocalLogged(ctx, stack, host, action, actor, brokerRemoval, log.Printf)
}

// admitLocalLogged is admitLocal with where its refusals are logged: a drift
// check, asked every 30 seconds while a page is open, logs none.
func (s *Service) admitLocalLogged(ctx context.Context, stack, host, action, actor string, brokerRemoval bool, logf func(string, ...any)) (overridden bool, err error) {
	if host != LocalHost {
		return false, nil
	}
	if s.Quarantine == nil {
		logf("stack %s: %s for %s refused: the process quarantine is not configured", stack, cmp.Or(action, ActionUp), actorSource(actor))
		return false, ErrNoQuarantine
	}
	if err := s.Quarantine(stack); err != nil {
		logf("stack %s: %s for %s refused by the process quarantine: %v", stack, cmp.Or(action, ActionUp), actorSource(actor), err)
		if errors.Is(err, ErrNoQuarantine) {
			return false, ErrNoQuarantine
		}
		return false, ErrQuarantined
	}
	// A recover takes no project, but can start the containers it puts back.
	if s.LocalGate == nil || (!NeedsProject(action) && action != ActionRecover) {
		return false, nil
	}
	if err := s.LocalGate(ctx, stack); err != nil {
		// A reviewed removal that acknowledges the broker's labels is let past
		// the two causes the gate marks for it, and no other: state that cannot
		// be read or matched still refuses.
		var ack interface{ AcknowledgesBrokerRemoval() bool }
		if brokerRemoval && removes(action) && errors.As(err, &ack) && ack.AcknowledgesBrokerRemoval() {
			return true, nil
		}
		if action == "" {
			action = ActionUp
		}
		logf("stack %s: %s for %s refused by the legacy secret gate: %v", stack, action, actorSource(actor), err)
		var c interface{ LegacyCause() string }
		if errors.As(err, &c) {
			return false, &LegacySecretError{Cause: c.LegacyCause()}
		}
		return false, &LegacySecretError{}
	}
	return false, nil
}

// noteOverride logs that a person's reviewed removal went ahead past the legacy
// gate's refusal of the broker's labels or record.
func noteOverride(stack, action, actor string) {
	log.Printf("stack %s: %s for %s goes ahead past the legacy secret gate: a person acknowledged the broker's labels", stack, action, actorSource(actor))
}

// LegacySecretError is LocalGate's refusal, with the cause that applies when
// the gate gave one in its fixed words. It is ErrLegacySecret to errors.Is.
type LegacySecretError struct{ Cause string }

func (e *LegacySecretError) Error() string {
	if e.Cause == "" {
		return ErrLegacySecret.Error()
	}
	return "Brine does not deploy, start, restart or tear down this stack: " + e.Cause
}

func (e *LegacySecretError) Is(target error) bool { return target == ErrLegacySecret }

// actorSource names where a request came from, for the log, by its actor:
// a webhook, Git auto-deploy, or a person on the pages or the API.
func actorSource(actor string) string {
	switch {
	case strings.HasPrefix(actor, "webhook: "):
		return actor
	case strings.HasPrefix(actor, "git: "):
		return "Git auto-deploy"
	case strings.HasPrefix(actor, "brine: "):
		return strings.TrimPrefix(actor, "brine: ")
	case actor == "":
		return "an unnamed request"
	}
	return "a person (" + actor + ") on the pages or the API"
}

// MaxJobName bounds a job name a request can carry.
const MaxJobName = 256

// NeedsRetry reports whether err is Dill refusing job because its last attempt
// has no known exit, the one thing RetryJob is for. Dill v0.29.0 gives that no
// reason of its own, so its wording is what says it; any other wording is not a
// reason to offer a retry. The refusal of a job that runs before this one names
// that job, so it does not match.
func NeedsRetry(err error, job string) bool {
	var refused *Refused
	return errors.As(err, &refused) && refused.Refusal.GetReason() == "invalid_request" && job != "" &&
		strings.Contains(refused.Refusal.GetDetail(), "`dill job "+job+" --retry`")
}

// ReasonBrokerManaged is Dill's refusal of a stack whose containers carry its
// secret broker or secret-enabled labels.
const ReasonBrokerManaged = "broker_managed"

// labelledContainers names the stack's containers that carry Dill's secret
// broker or secret-enabled labels, with those labels, or nil when the host
// does not list them.
func labelledContainers(ctx context.Context, c agentapi.HostServiceClient, stack string) []string {
	out, _ := listLabelled(ctx, c, stack)
	return out
}

// listLabelled is labelledContainers with the host's failure to list them.
func listLabelled(ctx context.Context, c agentapi.HostServiceClient, stack string) ([]string, error) {
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, ct := range list.GetContainers() {
		if ct.GetStack() != stack {
			continue
		}
		var labels []string
		for k := range ct.GetLabels() {
			if k == "dill.secret-enabled" || strings.HasPrefix(k, "dill.broker") {
				labels = append(labels, k)
			}
		}
		if len(labels) == 0 {
			continue
		}
		sort.Strings(labels)
		out = append(out, strings.TrimPrefix(ct.GetName(), "/")+" ("+strings.Join(labels, ", ")+")")
	}
	sort.Strings(out)
	return out, nil
}

// Why a stop or down was planned without the project.
const (
	FallbackSource   = "source_unreadable"
	FallbackEvaluate = "project_does_not_evaluate"
)

// planRemoval plans a stop or down with the project, falling back to the stack's
// labels when the files cannot be read or the host cannot evaluate them. Any
// other refusal is the host's answer and is returned as it is.
func (s *Service) planRemoval(ctx context.Context, c agentapi.HostServiceClient, in PlanInput, action string) (*agentapi.UploadProjectResponse, *agentapi.DeployRequest, *agentapi.DeployPlan, string, error) {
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
			var refused *Refused
			if !errors.As(err, &refused) || (BaseReason(refused.Refusal.GetReason()) != "invalid_config" && refused.Refusal.GetReason() != "evaluation_failed") {
				return nil, nil, nil, "", err
			}
			fallback = FallbackEvaluate
		} else if se := (*SourceError)(nil); !errors.As(err, &se) {
			// The host refused or dropped the upload. That is its answer, not a
			// project Brine could not read.
			return nil, nil, nil, "", err
		}
	}
	plan, err := s.planAsk(ctx, c, bare)
	if err != nil {
		return nil, nil, nil, "", err
	}
	return nil, bare, plan, fallback, nil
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

// The phases of a Plan that can run out of time.
const (
	PhaseStack  = "stack"  // waiting for another request on the stack
	PhaseAnswer = "answer" // waiting for the host or the local engine
	PhaseUpload = "upload" // sending the project to the host
)

// TimeoutError is a Plan that ran out of time in one phase with no answer.
type TimeoutError struct {
	Phase string
	Err   error
}

func (e *TimeoutError) Error() string {
	return "the plan's " + e.Phase + " did not finish in time: " + e.Err.Error()
}
func (e *TimeoutError) Unwrap() error { return e.Err }

// bounded runs fn under a deadline of its own. Running out of time with no real
// answer is reported as a TimeoutError in phase, whatever error fn made of it:
// a local check whose engine read hit the deadline may say only that it could
// not read. The error stays wrapped, so a refusal stays one. A refusal from the
// host is its answer and is returned as it is.
func bounded[T any](ctx context.Context, d time.Duration, phase string, fn func(context.Context) (T, error)) (T, error) {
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

func (s *Service) planUpload(ctx context.Context, c agentapi.HostServiceClient, in PlanInput) (*agentapi.UploadProjectResponse, error) {
	return bounded(ctx, PlanUploadTimeout, PhaseUpload, func(ctx context.Context) (*agentapi.UploadProjectResponse, error) {
		return s.upload(ctx, c, in)
	})
}

func (s *Service) planAsk(ctx context.Context, c agentapi.HostServiceClient, req *agentapi.DeployRequest) (*agentapi.DeployPlan, error) {
	return bounded(ctx, PlanAnswerTimeout, PhaseAnswer, func(ctx context.Context) (*agentapi.DeployPlan, error) {
		return s.plan(ctx, c, req)
	})
}

// FallbackError means a stop or down would have run by labels, without the
// project, and nobody was there to review that.
type FallbackError struct{ Fallback string }

func (e *FallbackError) Error() string {
	return "the project could not be used (" + e.Fallback + "), so the request would run by labels; it needs a person to review it"
}

// SourceError is a failure to read the stack's own files, as opposed to the
// host refusing or dropping an upload. Only it means "Brine could not read the
// project".
type SourceError struct{ err error }

func (e *SourceError) Error() string { return e.err.Error() }
func (e *SourceError) Unwrap() error { return e.err }

// uploadBusy reports whether an agent refused an upload because others are
// running. Releases up to v0.19 say so as a limit, by these words.
func uploadBusy(err error) bool {
	switch agentapi.ReasonOf(err) {
	case agentapi.ReasonBusy:
		return true
	case agentapi.ReasonLimitExceeded:
		return status.Convert(err).Message() == "too many uploads are running"
	}
	return false
}

func (s *Service) upload(ctx context.Context, c agentapi.HostServiceClient, in PlanInput) (_ *agentapi.UploadProjectResponse, err error) {
	defer func() {
		if uploadBusy(err) {
			err = ErrHostBusy
		}
	}()
	archive, err := in.Source.Archive()
	if err != nil {
		return nil, &SourceError{err}
	}
	defer archive.Close()
	stream, err := c.UploadProject(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: in.Stack}}}); err != nil {
		return nil, uploadError(stream, err)
	}
	h := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		n, rerr := archive.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			chunk := append([]byte(nil), buf[:n]...)
			if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: chunk}}); err != nil {
				return nil, uploadError(stream, err)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, &SourceError{rerr}
		}
	}
	if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_End{End: &agentapi.UploadEnd{Sha256: h.Sum(nil)}}}); err != nil {
		return nil, uploadError(stream, err)
	}
	return stream.CloseAndRecv()
}

// uploadError prefers the agent's own answer to the bare end of the stream.
func uploadError(stream agentapi.HostService_UploadProjectClient, sendErr error) error {
	if _, err := stream.CloseAndRecv(); err != nil {
		return err
	}
	return sendErr
}

// onHost is what a host already has of a stack Brine has not deployed there.
type onHost struct {
	containers bool     // containers of the stack, noted for this machine only
	resources  bool     // containers, or resources the plan acts on or reuses
	volumes    []string // volumes of the stack's name, with their data
	// other are those of volumes that Dill did not make, by Compose project.
	other          map[string]string
	volumesUnknown bool // whether there are any could not be read
	others         bool // containers of the stack that no update set aside
}

func (o onHost) needsTakeOver() bool {
	return o.resources || len(o.volumes) > 0 || o.volumesUnknown
}

// stackVolumes names the volumes on the host that a deploy of a stack of this
// name would use with their data: those Dill made for one, and those Dill did
// not make that are named <stack>_<volume>, the name it gives a volume a project
// declares. Dill's plan lists no plain declaration, so the name is what tells;
// other holds the second kind, each with its Compose project, or empty. One the
// stack's own containers mount is already its own. A volume the plan names as
// external is wanted on purpose and is left out, as is one a container in aside
// mounts: an interrupted update's, not an earlier stack's. Volumes that cannot be
// read, or whose owners the agent does not report, are unknown and never none.
func stackVolumes(ctx context.Context, c agentapi.HostServiceClient, stack string, plan *agentapi.DeployPlan, aside map[string]bool) (names []string, other map[string]string, unknown bool) {
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	list, err := c.ListResources(ctx, &agentapi.ListResourcesRequest{})
	if err != nil || list.GetVolumes() == nil || !list.GetVolumes().GetStacksReported() {
		return nil, nil, true
	}
	containers, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, nil, true
	}
	own := map[string]bool{}
	for _, ct := range containers.GetContainers() {
		if ct.GetStack() == stack {
			own[ct.GetName()] = true
		}
	}
	external := map[string]bool{}
	for _, ch := range plan.GetChanges() {
		if ch.GetExternal() && ch.GetResource().GetKind() == "volume" {
			external[ch.GetResource().GetName()] = true
		}
	}
	for _, v := range list.GetVolumes().GetItems() {
		foreign := v.GetStack() == "" && strings.HasPrefix(v.GetName(), stack+"_") &&
			!slices.ContainsFunc(v.GetContainers(), func(n string) bool { return own[n] })
		if (v.GetStack() != stack && !foreign) || external[v.GetName()] || slices.ContainsFunc(v.GetContainers(), func(n string) bool { return aside[n] }) {
			continue
		}
		names = append(names, v.GetName())
		if foreign {
			if other == nil {
				other = map[string]string{}
			}
			other[v.GetName()] = v.GetComposeProject()
		}
	}
	sort.Strings(names)
	return names, other, false
}

// volumesTimeout bounds the volume listing of a take-over check, so that a host
// that does not answer it is asked about rather than failing the plan.
const volumesTimeout = 30 * time.Second

// takeOver decides whether the host has this stack from outside Brine, or data
// left from an earlier stack of its name. A stack is taken over only after an
// explicit review, and never when its containers carry Dill's secret broker or
// secret-enabled labels.
//
// A local stack is Brine's own, as it was for the dill program, which never
// asked who deployed it: its containers are never a take-over, but are checked
// for those labels on every deploy. Only volumes left from an earlier stack of
// its name, or under it, are asked about, while the stack has no containers and this machine's
// agent has neither deployed it nor seen its containers.
func (s *Service) takeOver(ctx context.Context, c agentapi.HostServiceClient, in PlanInput, born time.Time, plan *agentapi.DeployPlan) (onHost, error) {
	var found onHost
	local := in.Host == LocalHost
	if !local {
		deployed, err := s.Store.DeployedOrMayHave(in.Stack, in.Host, born)
		if err != nil {
			return found, err
		}
		if deployed {
			return found, nil
		}
	}
	for _, ch := range plan.GetChanges() {
		switch ch.GetVerb() {
		case "create", "pull", "run":
		default:
			// What the recipe names as external is not the stack's own.
			found.resources = found.resources || !ch.GetExternal()
		}
	}
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return onHost{}, err
	}
	aside := map[string]bool{}
	for _, ct := range list.GetContainers() {
		if ct.GetStack() != in.Stack {
			continue
		}
		found.containers = local
		// One an update set aside is that update's, which a recover settles, and
		// not something an earlier stack left.
		if engine.SetAside(engine.ContainerInfo{Name: ct.GetName(), Stack: ct.GetStack()}) {
			aside[ct.GetName()] = true
		} else {
			found.resources, found.others = true, true
		}
		for k := range ct.GetLabels() {
			if k == "dill.secret-enabled" || strings.HasPrefix(k, "dill.broker") {
				return onHost{}, ErrTakeOverLabel
			}
		}
	}
	if local {
		// What the plan reuses is the stack's own here, so only volumes can ask.
		found = onHost{containers: found.containers}
		if found.containers {
			return found, nil
		}
		deployed, err := s.Store.DeployedLocally(in.Stack, born)
		if err != nil || deployed {
			return found, err
		}
	}
	found.volumes, found.other, found.volumesUnknown = stackVolumes(ctx, c, in.Stack, plan, aside)
	return found, nil
}

// stackOnHost reports whether the host has a container of the stack. A listing
// that fails counts as none, which can only make a later deploy ask.
func stackOnHost(ctx context.Context, c agentapi.HostServiceClient, stack string) bool {
	ctx, cancel := context.WithTimeout(ctx, volumesTimeout)
	defer cancel()
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	return err == nil && slices.ContainsFunc(list.GetContainers(), func(ct *agentapi.Container) bool { return ct.GetStack() == stack })
}

// Request rebuilds the request a record was reviewed with, adding the current
// variables. It fails when they differ from the review.
func (s *Service) Request(r *Record, vars map[string]string) (*agentapi.DeployRequest, error) {
	var req agentapi.DeployRequest
	if err := protojson.Unmarshal(r.Request, &req); err != nil {
		return nil, ErrUnreadable
	}
	if want := protoActions[r.ActionName()]; req.Action != want || (req.Pull != pullPolicy(r.ActionName(), false) && req.Pull != pullPolicy(r.ActionName(), true)) {
		return nil, ErrUnreadable
	}
	if req.Recipe == nil {
		// Only a stop or down of the whole stack found by labels has no project,
		// and then there are no variables to have changed.
		if NeedsProject(r.ActionName()) || len(req.Services) > 0 {
			return nil, ErrUnreadable
		}
		return &req, nil
	}
	digest, err := s.Store.Digest(vars)
	if err != nil {
		return nil, err
	}
	if !hmac.Equal([]byte(digest), []byte(r.VariablesDigest)) {
		return nil, ErrVariables
	}
	req.Recipe.Variables = vars
	return &req, nil
}

// PlanOf decodes the stored plan for display.
func PlanOf(r *Record) (*agentapi.DeployPlan, error) {
	var p agentapi.DeployPlan
	if err := protojson.Unmarshal(r.Plan, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// ResultOf decodes the last result Dill gave, or nil.
func ResultOf(r *Record) *agentapi.DeployResult {
	if len(r.Result) == 0 {
		return nil
	}
	var res agentapi.DeployResult
	if protojson.Unmarshal(r.Result, &res) != nil {
		return nil
	}
	return &res
}

// keep saves what Dill answered. The caller holds the stack's lock and passes
// the record as it is on disk, so nothing another call saved is lost. A final
// outcome never goes back to running, and a success promotes the secret files
// the request needed, however Brine learned of it.
func (s *Service) keep(r *Record, res *agentapi.DeployResult) error {
	wasFinal := r.Final()
	if wasFinal && (res.GetOutcome() == OutcomeRunning || res.GetOutcome() == "") {
		return nil
	}
	// Dill drops the resources of old requests from its journal, so an answer
	// without them does not replace those kept here.
	if wasFinal && res.GetOutcome() == r.Outcome && len(res.GetResources()) == 0 {
		res.Resources = ResultOf(r).GetResources()
	}
	// Dill does not keep why it declined: only the answer of the Apply has it,
	// and a later Status must not lose it.
	if before := ResultOf(r); res.GetOutcome() == OutcomeDeclined && len(res.GetChecks()) == 0 && res.GetDetail() == "" {
		res.Checks, res.Detail = before.GetChecks(), before.GetDetail()
	}
	// While a request runs, Dill's record holds a step that has begun as it
	// would read if the process ended in it: unknown, interrupted. It has not.
	if res.GetOutcome() == OutcomeRunning {
		for _, step := range res.GetResources() {
			if step.GetState() == "unknown" && step.GetReason() == "interrupted" {
				step.State, step.Reason, step.Detail = "running", "", ""
			}
		}
	}
	data, err := protojson.Marshal(res)
	if err != nil {
		return err
	}
	r.Result = data
	r.Outcome = res.GetOutcome()
	r.Reason = res.GetReason()
	r.Acknowledged = res.GetAcknowledged()
	if r.Outcome != "" {
		r.State = StateRecorded
	}
	if r.Final() && r.AfterSave == nil {
		r.AfterSave = s.afterSave(context.Background(), r)
	}
	if r.Final() && r.HostRemovals == nil {
		r.HostRemovals = s.hostRemovals(context.Background(), r)
	}
	if err := s.Store.Save(r); err != nil {
		return err
	}
	s.settleSecrets(r)
	return nil
}

// Info is what the review page needs to start an apply.
type ApplyInput struct {
	Stack     string
	RequestID string
	Host      string // the stack's current host; never taken from the request
	Actor     string
	Variables map[string]string
	TakeOver  bool // the operator confirmed taking over a stack Brine did not deploy
	// Confirm is the stack name the operator typed. A teardown is sent only
	// when it is the stack's exact name.
	Confirm string
	// RestoreUnrecorded are the IDs of the snapshots the operator confirmed
	// restoring though no record of this stack saved them.
	RestoreUnrecorded []string
	// BeforeSend, when set, runs once every check has passed and before the
	// request is saved as sending. If it fails, nothing is sent.
	BeforeSend func() error
	// brokerMigration lets a request that acknowledges the broker's labels be
	// sent on a stack the retired broker protects. Only RemoveForBroker sets it,
	// for the plan it has just made, so a review it left behind (Brine stopped
	// between the two) cannot be applied from the stack page, which would skip
	// the broker page's cleanup.
	brokerMigration bool
}

// Apply sends a reviewed request. It saves the record as sending, durably,
// before the call and never sends the same ID again. The returned Run follows the
// output; the outcome is saved when Dill answers.
func (s *Service) Apply(ctx context.Context, in ApplyInput) (*Run, error) {
	unlock := s.lock(in.Stack)
	defer unlock()
	born, err := s.known(in.Stack)
	if err != nil {
		return nil, err
	}
	rec, err := s.Store.Load(in.Stack, in.RequestID)
	if err != nil {
		return nil, err
	}
	if rec.CreatedAt.Before(born) { // a review of a deleted stack of this name
		return nil, ErrNotReviewed
	}
	noteRecord(ctx, rec)
	if rec.State != StateReviewed {
		return nil, ErrNotReviewed
	}
	if rec.Host != in.Host {
		return nil, errors.New("the stack's host changed since the review")
	}
	blocking, err := s.Store.Unresolved(in.Stack)
	if err != nil {
		return nil, err
	}
	if blocking != nil {
		return nil, &BlockedError{blocking}
	}
	if !in.TakeOver {
		if err := rec.NeedsTakeOver(); err != nil {
			return nil, err
		}
	}
	// The acknowledgement is read from the request that was reviewed, the one
	// that is sent, so nothing else can add or remove it.
	acknowledged := rec.BrokerRemoval()
	if acknowledged && !removes(rec.ActionName()) {
		return nil, ErrUnreadable
	}
	if rec.ConfirmedByName() && (rec.Stack == "" || in.Confirm != rec.Stack) {
		return nil, ErrConfirmStack
	}
	for _, u := range rec.Unrecorded {
		if !slices.Contains(in.RestoreUnrecorded, u.ID) {
			return nil, ErrUnrecordedSnapshot
		}
	}
	// Read again: the stack may have become protected since the review, and a
	// state that cannot be read refuses.
	if acknowledged && s.Secrets != nil {
		if protected, err := s.Secrets.IsProtected(rec.Stack); err != nil {
			return nil, err
		} else if protected && !in.brokerMigration {
			return nil, ErrBroker
		}
	}
	// Checked again: the record or the containers may have changed since the
	// review.
	overridden, err := s.admitLocal(ctx, rec.Stack, rec.Host, rec.ActionName(), cmp.Or(in.Actor, rec.Actor), acknowledged)
	if err != nil {
		return nil, err
	}
	if overridden {
		noteOverride(rec.Stack, rec.ActionName(), cmp.Or(in.Actor, rec.Actor))
	}
	client, desc, err := s.describe(ctx, rec.Host, rec.ActionName())
	if err != nil {
		return nil, err
	}
	if desc.GetEngine().GetId() != rec.EngineID {
		return nil, ErrEngineChanged
	}
	req, err := s.Request(rec, in.Variables)
	if err != nil {
		return nil, err
	}
	// Likewise the images: without them it would deploy by tag.
	if pinned(req) && !supportOf(desc).PinnedImages {
		return nil, ErrPinnedUnsupported
	}
	// Likewise what it saves, restores, accepts or removes: an older agent
	// ignores them.
	if err := snapshotPlanError(desc.GetDeploy(), req); err != nil {
		return nil, err
	}
	// Asked again: the agent may have been replaced by an older one since the
	// review, and it would run this without the rollback.
	if req.GetRollback() && !recovers(desc.GetDeploy()) {
		return nil, ErrRollbackUnsupported
	}
	var plan agentapi.DeployPlan
	if err := protojson.Unmarshal(rec.Plan, &plan); err != nil {
		return nil, ErrUnreadable // nothing was sent
	}
	switch rec.ActionName() {
	case ActionUp, ActionUpdate:
		if err := s.prepareSecrets(ctx, client, desc, rec, req); err != nil {
			return nil, err
		}
	case ActionStart, ActionRestart, ActionJob:
		// The files are written again, as the dill program writes them before a
		// start or restart. Only a deploy settles what the stack requires.
		if _, err := s.writeSecrets(ctx, client, desc, rec.Stack, rec.Host, req.GetRecipe()); err != nil {
			return nil, err
		}
	}
	if in.BeforeSend != nil {
		if err := in.BeforeSend(); err != nil {
			return nil, err
		}
	}
	// From here the request may reach the host whatever happens to this call.
	rec.State = StateSending
	rec.Actor = in.Actor
	sent := time.Now().UTC()
	rec.SentAt = &sent
	if err := s.Store.Save(rec); err != nil {
		return nil, err
	}
	var done func(*Record)
	if s.Journal != nil {
		done = s.Journal.Begin(ctx, rec)
	}
	run := newRun(rec.Stack, rec.RequestID)
	s.mu.Lock()
	s.runs[rec.RequestID] = run
	s.mu.Unlock()
	// The operation does not end with the browser's connection.
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), readBound)
	go func() {
		defer cancel()
		s.drive(callCtx, client, rec.Stack, rec.RequestID, plan.GetDigest(), req, run, done)
		s.mu.Lock()
		delete(s.runs, rec.RequestID)
		s.mu.Unlock()
	}()
	return run, nil
}

func (s *Service) drive(ctx context.Context, c agentapi.HostServiceClient, stack, id, digest string, req *agentapi.DeployRequest, run *Run, done func(*Record)) {
	defer run.finish()
	// final is the record as saved when Dill's answer was kept; nil otherwise.
	var final *Record
	if done != nil {
		defer func() { done(final) }()
	}
	stream, err := c.Apply(ctx, &agentapi.ApplyRequest{RequestId: id, Request: req, Digest: digest})
	if err != nil {
		run.setError(err)
		return
	}
	// save applies Dill's answer to the record as it is now, under the lock.
	save := func(f func(rec *Record) error) {
		unlock := s.lock(stack)
		defer unlock()
		rec, err := s.Store.Load(stack, id)
		if err == nil {
			err = f(rec)
		}
		if err != nil {
			run.setError(err)
			return
		}
		final = rec
		if rec.Final() {
			s.retire(rec)
		}
	}
	for {
		m, err := stream.Recv()
		if err != nil {
			if err != io.EOF {
				run.setError(err)
			}
			return
		}
		switch {
		case m.GetEvent() != nil:
			run.add(m.GetEvent())
		case m.GetResult() != nil:
			var unknown *[]Unknown
			touched := len(req.GetRestore())+len(req.GetAcceptData()) > 0 && m.GetResult().GetOutcome() != OutcomeSucceeded &&
				m.GetResult().GetOutcome() != OutcomeDeclined
			// A declined result has the reason alone; the plan says whose.
			declined := m.GetResult().GetReason() == ReasonDataUnknown
			if (touched || declined) && req.GetRecipe() != nil {
				unknown = s.askUnknown(ctx, c, req)
			}
			save(func(rec *Record) error {
				if unknown != nil && touched {
					rec.HostUnknown = unknown
				}
				return s.keep(rec, m.GetResult())
			})
			if unknown != nil && declined && final != nil {
				s.note(ctx, c, stack, final.Host, *unknown, false)
			}
			run.setResult(m.GetResult())
			return
		case m.GetRefusal() != nil:
			ref := m.GetRefusal()
			run.setRefusal(ref)
			if ref.GetReason() == "request_id_reused" {
				return // an earlier call with this ID exists; Status tells which
			}
			save(func(rec *Record) error {
				if rec.Final() {
					return nil
				}
				rec.State, rec.Outcome, rec.Reason = StateRecorded, OutcomeDeclined, ref.GetReason()
				return s.Store.Save(rec)
			})
			if ref.GetReason() == ReasonDataUnknown && final != nil {
				s.note(ctx, c, stack, final.Host, unknownOf(ref.GetDataUnknown()), false)
			}
			return
		}
	}
}

// Journal hears each request Apply sends, whoever sent it. Begin runs once the
// request is saved as sending and before it is sent; the func it returns runs
// once when the request's drive ends, with the record as saved, or nil when no
// final answer was saved (an unknown outcome). Begin must not fail the request,
// and what it records never reaches Dill or the request's outcome.
type Journal interface {
	Begin(ctx context.Context, rec *Record) (done func(final *Record))
}

// Refresh reads Dill's record of the request and saves it. found is false when
// Dill has no record of the ID, which does not prove it never will.
func (s *Service) Refresh(ctx context.Context, stack, id, host string) (rec *Record, found bool, err error) {
	unlock := s.lock(stack)
	defer unlock()
	rec, err = s.Store.Load(stack, id)
	if err != nil {
		return nil, false, err
	}
	if rec.State == StateReviewed {
		return rec, false, nil
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, false, err
	}
	resp, err := c.Status(ctx, &agentapi.StatusRequest{RequestId: id})
	if err != nil {
		return rec, false, err
	}
	return s.answer(rec, resp.GetAnswer())
}

func (s *Service) answer(rec *Record, a *agentapi.RecordAnswer) (*Record, bool, error) {
	if res := a.GetResult(); res != nil {
		return rec, true, s.keep(rec, res)
	}
	ref := a.GetRefusal()
	if ref.GetReason() == "not_found" {
		return rec, false, nil
	}
	return rec, false, &Refused{Refusal: ref}
}

// Cancel asks the host to cancel the request and saves the record it answers,
// which may still be running.
func (s *Service) Cancel(ctx context.Context, stack, id string) (*Record, error) {
	unlock := s.lock(stack)
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	now := time.Now().UTC()
	rec.CancelRequestedAt = &now
	if err := s.Store.Save(rec); err != nil {
		return rec, err
	}
	resp, err := c.Cancel(ctx, &agentapi.CancelRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	rec, _, err = s.answer(rec, resp.GetAnswer())
	return rec, err
}

// Acknowledge records that an operator inspected the host after an unknown
// outcome. The outcome stays unknown.
func (s *Service) Acknowledge(ctx context.Context, stack, id string) (*Record, error) {
	unlock := s.lock(stack)
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	if rec.Outcome != OutcomeUnknown {
		return rec, errors.New("only an unknown outcome is acknowledged")
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	resp, err := c.Acknowledge(ctx, &agentapi.AcknowledgeRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	rec, _, err = s.answer(rec, resp.GetAnswer())
	return rec, err
}

// Fence makes Dill refuse the ID forever, for a request whose send was lost and
// that Dill has no record of. It cannot be used on a request Dill is running.
func (s *Service) Fence(ctx context.Context, stack, id string) (*Record, error) {
	unlock := s.lock(stack)
	defer unlock()
	rec, err := s.loadSent(ctx, stack, id)
	if err != nil {
		return nil, err
	}
	if rec.State != StateSending {
		return rec, errors.New("only a request Dill never answered is fenced")
	}
	c, err := s.Dir.Client(rec.Host)
	if err != nil {
		return rec, err
	}
	resp, err := c.Fence(ctx, &agentapi.FenceRequest{RequestId: id})
	if err != nil {
		return rec, err
	}
	res := resp.GetAnswer().GetResult()
	if res == nil {
		return rec, &Refused{Refusal: resp.GetAnswer().GetRefusal()}
	}
	rec.Fenced = res.GetReason() == "fenced"
	return rec, s.keep(rec, res)
}

func (s *Service) loadSent(ctx context.Context, stack, id string) (*Record, error) {
	rec, err := s.Store.Load(stack, id)
	if err != nil {
		return nil, err
	}
	noteRecord(ctx, rec)
	if rec.State == StateReviewed {
		return nil, ErrNotReviewed
	}
	return rec, nil
}

// noteRecord names the record's host, stack and source revision in the audit
// entry of the request acting on it: the Git commit when there is one, or else
// the digest of the archive that was uploaded.
func noteRecord(ctx context.Context, rec *Record) {
	revision := rec.Revision
	if revision == "" && rec.ArchiveDigest != "" {
		revision = "sha256:" + rec.ArchiveDigest
	}
	audit.NoteTarget(ctx, rec.Host, rec.Stack, revision)
}

// Discard removes a review that was never sent.
func (s *Service) Discard(stack, id string) error {
	unlock := s.lock(stack)
	defer unlock()
	rec, err := s.Store.Load(stack, id)
	if err != nil {
		return err
	}
	return s.Store.Delete(rec)
}

// Follow returns the in-memory run of a request, or nil if Brine is not driving
// it (it finished, or Brine restarted) or the request belongs to another stack.
func (s *Service) Follow(stack, id string) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil && r.Stack == stack {
		return r
	}
	return nil
}

// SetTarget runs change, which moves a stack to or from a host, while no
// request can start on the stack, and only if none is unresolved.
func (s *Service) SetTarget(stack string, change func() error) error {
	unlock := s.lock(stack)
	defer unlock()
	blocking, err := s.Store.Unresolved(stack)
	if err != nil {
		return err
	}
	if blocking != nil {
		return &BlockedError{blocking}
	}
	return change()
}
