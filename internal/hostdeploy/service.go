package hostdeploy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// Errors that the pages show in their own words.
var (
	ErrNotDeployable = Named("host_not_deployable", errors.New("this host cannot deploy right now"))
	// ErrNotReady is ErrNotDeployable where asking again can be answered
	// otherwise: the agent may deploy, and has not said yet what it can. It
	// has just started, or its engine did not answer in time.
	ErrNotReady error = alsoError{Named("host_not_ready", errors.New("this host cannot deploy right now: it is not ready yet")), ErrNotDeployable}
	// ErrHostBusy is an upload refused because the agent takes only two at once.
	ErrHostBusy      = Named("host_busy", NewNotSent("the host is busy with other uploads; try again"))
	ErrEngineChanged = Named("engine_changed", NewNotSent("the host's engine is not the one that was reviewed"))
	ErrVariables     = NewNotSent("the variables changed since the review")
	// ErrNotDeployedByBrine refuses an unattended down or teardown of a stack
	// Brine never deployed to the host: a stack's name can match containers
	// someone brought up by hand, and both remove them, so a person reads the
	// review first.
	ErrNotDeployedByBrine = Named("not_deployed_by_brine", NewNotSent("this stack was not deployed by Brine; removing it needs a person to review it"))
	ErrNeedsTakeOver      = Named("take_over_needs_review", NewNotSent("this stack was not deployed by Brine; confirm taking it over"))
	ErrTakeOverLabel      = Named("broker_stack", NewNotSent("the running containers use Dill's secret broker or secret-enabled labels; taking them over is not supported"))
	ErrNotReviewed        = NamedForAPI("review_replaced", errors.New("the request was already sent or no longer exists"))
	// ErrActionUnavailable refuses an action Brine does not know.
	ErrActionUnavailable = NewNotSent("there is no such action")
	// ErrConfirmStack refuses a teardown, restore or other change of data without
	// the stack's exact name typed. It is checked here, on the server, for every caller.
	ErrConfirmStack = Named("confirmation_mismatch", NewNotSent("the stack's exact name must be typed to confirm this"))
	// ErrServices refuses services on an action that takes the whole stack.
	ErrServices = NewNotSent("only start, stop and restart can be limited to services")
	// ErrStackGone refuses a plan or an apply of a stack Brine no longer has.
	ErrStackGone = NewNotSent("the stack is no longer in Brine")
	// ErrJobName refuses a job without a name, or a job name or retry on another
	// action.
	ErrJobName = NewNotSent("running a job needs the job's name, which no other action takes")
)

var protoActions = map[Action]agentapi.DeployAction{
	ActionUp:       agentapi.DeployAction_DEPLOY_ACTION_UP,
	ActionUpdate:   agentapi.DeployAction_DEPLOY_ACTION_UP,
	ActionStart:    agentapi.DeployAction_DEPLOY_ACTION_START,
	ActionStop:     agentapi.DeployAction_DEPLOY_ACTION_STOP,
	ActionRestart:  agentapi.DeployAction_DEPLOY_ACTION_RESTART,
	ActionDown:     agentapi.DeployAction_DEPLOY_ACTION_DOWN,
	ActionTeardown: agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN,
	ActionJob:      agentapi.DeployAction_DEPLOY_ACTION_JOB,
	ActionJobStart: agentapi.DeployAction_DEPLOY_ACTION_JOB_START,
	ActionRecover:  agentapi.DeployAction_DEPLOY_ACTION_RECOVER,
	ActionSave:     agentapi.DeployAction_DEPLOY_ACTION_SAVE,
}

// IsJob reports whether the action runs a job: waiting for it, or starting it.
func IsJob(action Action) bool { return action == ActionJob || action == ActionJobStart }

// ActorName is who asked as a job's run keeps it, which Dill bounds.
func ActorName(who string) string {
	const most = 200
	if len(who) > most {
		who = strings.ToValidUTF8(who[:most], "")
	}
	return who
}

// IsDeploy reports whether the action deploys the project: up, or an update.
// Both are Dill's up, so they need the same files, checks and review, and a
// success of either is a deploy. Empty is up.
func IsDeploy(action Action) bool {
	return action == "" || action == ActionUp || action == ActionUpdate
}

// pullPolicy is the policy a request for the action carries. Only an update
// overrides the project's own: never once Brine has pulled the images, so that
// what is applied is what was reviewed, else always, which pulls as it applies.
func pullPolicy(action Action, pulled bool) agentapi.PullPolicy {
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
// holds back.
func NeedsProject(action Action) bool {
	switch action {
	case "", ActionUp, ActionUpdate, ActionStart, ActionRestart, ActionTeardown, ActionJob, ActionJobStart, ActionSave:
		return true
	}
	return false
}

// writesSecrets reports whether the stack's secret files are written before
// the action, as the dill program prepares them before up, start and restart. A
// job's containers read them too, and a save's commands.
func writesSecrets(action Action) bool {
	return IsDeploy(action) || action == ActionStart || action == ActionRestart || IsJob(action) || action == ActionSave
}

// KnownAction reports whether Brine can ask a host for the action. Empty is up.
func KnownAction(a Action) bool {
	_, err := normalAction(a)
	return err == nil
}

func normalAction(a Action) (Action, error) {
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
type Refused struct{ Refusal *agentapi.Refusal }

// Reason is Dill's code for the refusal.
func (e *Refused) Reason() Reason { return Reason(e.Refusal.GetReason()) }

func (e *Refused) Error() string {
	if e.Reason() == "" {
		return "the host refused the request"
	}
	return "the host refused the request: " + string(e.Reason())
}

// Word is for WordOf.
func (e *Refused) Word(bool) string { return "plan_refused" }

// ReasonOf is Dill's code for the refusal err is, or "".
func ReasonOf(err error) Reason {
	if refused := (*Refused)(nil); errors.As(err, &refused) {
		return refused.Reason()
	}
	return ""
}

// LocalHost is the host ID of Brine's own agent, which deploys the stacks that
// run on this machine. Paired hosts have hexadecimal IDs, so it never names
// one, and it stays fixed: records and secret bindings are keyed by it.
const LocalHost = "local"

// Directory reaches paired hosts, and Brine's own agent as LocalHost.
type Directory interface {
	Client(id string) (agentapi.HostServiceClient, error)
}

// Deps is what a Service is made of. New refuses one without what the first part
// names: each is a rule of who and what may be deployed, or where that is kept.
type Deps struct {
	Dir   Directory
	Store *Store
	// Limits are the hosts' limits for apps without their own. Nil gives none.
	Limits *LimitStore
	// Known answers when the stack Brine has now was made, and errors for one it no
	// longer has. Plan and Apply ask it under the stack's lock, so a delete that
	// holds the lock (Hold) cannot be followed by a request for the stack it
	// removed. Records outlive a deleted stack; one made before this stack was is
	// another stack's and earns this one no trust.
	Known func(stack store.StackID) (*store.Stack, error)
	// StackState differs once any stack changed.
	StackState func() (string, error)
	// Approval is the stack's Needs a second person setting.
	Approval func(stack store.StackID) (*store.Approval, error)
	// Changers is everyone who changed what a plan of the stack reads since the
	// last approved deploy, and ChangesDeployed ends that once one succeeded.
	Changers        func(stack store.StackID) ([]string, error)
	ChangesDeployed func(stack store.StackID, through time.Time) error
	// Current is the stack's source and entrypoint as they are now.
	Current func(ctx context.Context, stack store.StackID) (Source, string, error)
	// Agents says whether an agent wrote the stack's source and nobody has applied
	// a plan of it.
	Agents AgentSources
	// Moving refuses a stack that is being moved to another host, with
	// ErrStackMoving or ErrMoveUnread.
	Moving func(stack store.StackID) error
	// Moved is the ID of the move that brought the stack to a host with its data,
	// or "". What that move wrote there is the stack's own.
	Moved func(stack store.StackID, host string) string

	// The rest is nil where a Brine has none of it.

	// HostName is what a host is called now, which its records keep.
	HostName func(host string) string

	Secrets *secretfiles.Manager
	// Journal hears each request Apply sends.
	Journal Journal
	// BackupJob is the job of the stack's backup schedule, "" without one.
	BackupJob func(ctx context.Context, stack store.StackID) (string, error)
	// Confined evaluates the stack's source in Brine for the secret files it asks
	// for, without its variables.
	Confined func(ctx context.Context, stack store.StackID) ([]secretfiles.Requirement, error)
	// Login is the saved login a host may use for a registry, or nil.
	Login func(host, registry string) (*agentapi.RegistryCredentials, error)
	// OnWaiting is told of a plan that was left waiting for approval.
	OnWaiting func(*Record)
	// OnEnded hears a request that got its outcome. It runs under the stack's
	// lock, so it only notes.
	OnEnded func(*Record)
}

// Service runs deploys. One Brine process owns it. Variables are read again at
// Apply, never stored.
type Service struct {
	Deps

	mu       sync.Mutex
	reviews  map[string]review // of disk usage, by ID
	external externalNames
	locks    map[store.StackID]chan struct{}
	runs     map[string]*Run
}

// New returns a Service, or an error that names what d must have and has not.
func New(d Deps) (*Service, error) {
	for _, need := range []struct {
		what    string
		missing bool
	}{
		{"Dir", d.Dir == nil}, {"Store", d.Store == nil}, {"Known", d.Known == nil}, {"StackState", d.StackState == nil},
		{"Approval", d.Approval == nil}, {"Changers", d.Changers == nil}, {"ChangesDeployed", d.ChangesDeployed == nil},
		{"Current", d.Current == nil}, {"Agents", d.Agents == nil}, {"Moving", d.Moving == nil}, {"Moved", d.Moved == nil},
	} {
		if need.missing {
			return nil, fmt.Errorf("deploys need %s", need.what)
		}
	}
	return &Service{Deps: d, locks: map[store.StackID]chan struct{}{}, runs: map[string]*Run{}}, nil
}

// busy reports whether the stack's lock is held, without waiting for it or
// keeping it.
func (s *Service) busy(stack store.StackID) bool {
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

func (s *Service) lock(stack store.StackID) func() {
	unlock, _ := s.lockCtx(context.Background(), stack)
	return unlock
}

// Hold takes the stack's lock, under which every request is planned and saved
// as sending, so that while it is held none starts. The caller releases it.
// It is refused for a stack that is being moved.
func (s *Service) Hold(ctx context.Context, stack store.StackID) (func(), error) {
	unlock, err := s.lockCtx(ctx, stack)
	if err != nil {
		return nil, err
	}
	if err := s.NotMoving(ctx, stack); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

func (s *Service) known(stack store.StackID) (born time.Time, err error) {
	st, err := s.Known(stack)
	if err != nil {
		return born, ErrStackGone
	}
	return st.CreatedAt, nil
}

// nameOf is what the host knows the stack by.
func (s *Service) nameOf(stack store.StackID) (string, error) {
	st, err := s.Known(stack)
	if err != nil {
		return "", ErrStackGone
	}
	return st.Name, nil
}

// mayAct refuses, under the stack's lock, a stack Brine no longer has, one ctx
// may not act on, since the name may be a later stack's by now, and one that is
// being moved. It answers when the stack was made.
func (s *Service) mayAct(ctx context.Context, stack store.StackID) (born time.Time, err error) {
	if born, err = s.known(stack); err != nil {
		return born, err
	}
	if !auth.MayStack(ctx, stack, born) {
		return born, ErrStackGone
	}
	return born, s.NotMoving(ctx, stack)
}

// unblocked refuses a stack with a request that is not resolved.
func (s *Service) unblocked(stack store.StackID, born time.Time) error {
	blocking, err := s.Store.UnresolvedSince(stack, born)
	if err == nil && blocking != nil {
		err = &BlockedError{blocking}
	}
	return err
}

// lockCtx takes the stack's lock, or gives up when ctx ends: a Plan behind
// one held by a hung engine ends at its own deadline rather than never.
func (s *Service) lockCtx(ctx context.Context, stack store.StackID) (func(), error) {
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

// named fills in what the host knows in's stack by.
func (s *Service) named(in *PlanInput) (err error) {
	in.name, err = s.nameOf(in.Stack)
	return err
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

// Discard removes a review that was never sent.
func (s *Service) Discard(stack store.StackID, id string) error {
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
func (s *Service) Follow(stack store.StackID, id string) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil && r.Stack == stack {
		return r
	}
	return nil
}

// SetTarget runs change, which moves a stack to or from a host, while no
// request can start on the stack, and only if none is unresolved.
func (s *Service) SetTarget(ctx context.Context, stack store.StackID, change func() error) error {
	unlock, err := s.Hold(ctx, stack)
	if err != nil {
		return err
	}
	defer unlock()
	born, err := s.known(stack)
	if err != nil {
		return err
	}
	if err := s.unblocked(stack, born); err != nil {
		return err
	}
	return change()
}

// LeaveHost is SetTarget for a stack moving off removed, a host that is no
// longer paired. A request sent there can never be answered, so it is marked as
// such, with its outcome as it was, and no longer blocks the stack. Any other
// unresolved request still does.
func (s *Service) LeaveHost(ctx context.Context, stack store.StackID, removed string, change func() error) error {
	unlock, err := s.Hold(ctx, stack)
	if err != nil {
		return err
	}
	defer unlock()
	born, err := s.known(stack)
	if err != nil {
		return err
	}
	records, err := s.Store.ListSince(stack, born)
	if err != nil {
		return err
	}
	for _, r := range records {
		if r.Unresolved() && r.Host != removed {
			return &BlockedError{r}
		}
	}
	for _, r := range records {
		if !r.Unresolved() {
			continue
		}
		r.HostGone = true
		if err := s.Store.Save(r); err != nil {
			return err
		}
	}
	return change()
}
