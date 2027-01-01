// Package deploys is what Brine does with a stack: deploy, update, restore, run
// one step of a run, move, deploy a new commit, and update by a rule. Pages, the
// API, webhooks, schedules, runs and moves all call it.
//
// It gathers what a request needs, refuses what must not be sent, and hands the
// request to package hostdeploy, which keeps its record and asks the stack's
// host. It knows nothing of HTTP and has no words for a page beyond its errors.
package deploys

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/jobclock"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/repos"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/updates"
	"github.com/umayr/brine/internal/webhooks"
)

// Deps is what a Service is made of. Stacks, Hosts, Dill and Git must be there.
type Deps struct {
	Stacks *store.FSStore
	Hosts  *Hosts
	// Requests is what sends requests. New adds every rule that only needs to know
	// the stacks, and has them go to Hosts unless a test says otherwise.
	Requests hostdeploy.Deps
	// Dill evaluates recipes in Brine and holds the stacks' locks.
	Dill *dill.Runner
	// Git reads the stacks that come from Git. Repos is nil where there is no
	// repository.
	Git   *git.Runner
	Repos *repos.Service
	// Versions keeps the versions of workspace stacks' files, or is nil.
	Versions *history.History
	// Engine is the kind of this machine's engine, docker when empty.
	Engine string
	// Waits names the services of a stack that wait for storage, and since when.
	Waits func(*store.Stack) ([]string, time.Time)
	// Here lists the containers on Brine's own machine, whether or not its own
	// agent runs. They cannot be read without it.
	Here func(context.Context) ([]engine.ContainerInfo, error)
	// Checks is the file the checks for newer images are kept in. Nothing is
	// checked without one.
	Checks string
	// Webhooks is the store of update rules and events, once it is open. It is
	// nil where it could not be opened, and without sign-in.
	Webhooks func() *webhooks.Service
	// Timeout bounds one deploy, and a pull of a checkout. Zero is no bound.
	Timeout time.Duration
	// Standing is who may still deploy when a wait ends; without it no person
	// waits. WaitFile keeps what waits, which is otherwise forgotten.
	Standing Standing
	WaitFile string
	// ScheduleFile keeps what is known of the job schedules, which is otherwise
	// forgotten.
	ScheduleFile string
	// Zone is the time zone of a schedule that names none. Nil is UTC, kept in
	// memory.
	Zone *jobclock.Setting
	// AuditStart records that a job is started by its schedule, and returns what
	// records how that went.
	AuditStart func(stack *store.Stack, job string) func(started bool)
	// AuditSave is AuditStart for a save of services' data.
	AuditSave func(stack *store.Stack, services []string) func(started bool)
}

// Service does what is asked with a stack. A nil one, in a Handler that a
// test made without deploys, has no host and no records, and says so.
type Service struct {
	Requests *hostdeploy.Service
	hosts    *Hosts
	stacks   *store.FSStore
	dill     *dill.Runner
	git      *git.Runner
	repos    *repos.Service
	versions *history.History
	engine   string
	timeout  time.Duration
	waits    func(*store.Stack) ([]string, time.Time)
	here     func(context.Context) ([]engine.ContainerInfo, error)

	webhooks func() *webhooks.Service
	updates  *updates.Checker

	facts   factsCache
	drifts  driftCache
	sources sourceCache
	counts  countCache
	saved   savedChecks
	// last is what the last Git auto-deploy pass of each stack came to.
	lastMu sync.Mutex
	last   map[store.StackID]AutoDeployStatus

	standing Standing
	held     *waitStore
	waiter   waiter
	starts   startAgain
	seen     seenRuns
	// schedules, sched, zone, auditStart and auditSave are the clock of the
	// schedules of jobs and saves.
	schedules  *scheduleStore
	sched      scheduler
	zone       *jobclock.Setting
	auditStart func(*store.Stack, string) func(bool)
	auditSave  func(*store.Stack, []string) func(bool)
	// auto makes the passes of Git auto-deploy, once there is one.
	auto *AutoDeployer
	// Maintained, set at startup, reports whether a stack is stopped for
	// maintenance.
	Maintained func(*store.Stack) bool
}

// New returns a Service, and gives d.Dill the rule of what it holds back.
func New(d Deps) (*Service, error) {
	switch {
	case d.Stacks == nil:
		return nil, errors.New("deploys need the stacks")
	case d.Hosts == nil:
		return nil, errors.New("deploys need the hosts")
	case d.Dill == nil:
		return nil, errors.New("deploys need the recipes' runner")
	case d.Git == nil:
		return nil, errors.New("deploys need Git")
	}
	s := &Service{hosts: d.Hosts, stacks: d.Stacks, dill: d.Dill, git: d.Git, repos: d.Repos, versions: d.Versions, engine: d.Engine, timeout: d.Timeout, waits: d.Waits, here: d.Here, webhooks: d.Webhooks, last: map[store.StackID]AutoDeployStatus{},
		standing: d.Standing, held: openWaitStore(d.WaitFile), waiter: newWaiter(), starts: newStartAgain(),
		seen:      seenRuns{stacks: map[store.StackID]*runsOf{}, every: runsEvery},
		schedules: openScheduleStore(d.ScheduleFile), sched: newScheduler(), zone: d.Zone, auditStart: d.AuditStart, auditSave: d.AuditSave}
	if s.zone == nil {
		s.zone = jobclock.OpenZone("", "", false)
	}
	r := d.Requests
	if r.Dir == nil {
		r.Dir = d.Hosts
	}
	r.Known = func(stack store.StackID) (*store.Stack, error) {
		return s.stacks.Get(stack)
	}
	r.StackState = func() (string, error) {
		stacks, err := s.stacks.List()
		if err != nil {
			return "", err
		}
		var out []string
		for _, st := range stacks {
			out = append(out, st.Name+" "+st.UpdatedAt.UTC().Format(time.RFC3339Nano))
		}
		slices.Sort(out)
		return strings.Join(out, "\n"), nil
	}
	r.Approval = func(stack store.StackID) (*store.Approval, error) {
		st, err := s.stacks.Get(stack)
		if err != nil {
			return nil, err
		}
		return st.Approval, nil
	}
	r.Changers, r.ChangesDeployed, r.Agents = s.stacks.Changers, s.stacks.ChangesDeployed, s.stacks
	r.Current = func(ctx context.Context, name store.StackID) (hostdeploy.Source, string, error) {
		st, err := s.stacks.Get(name)
		if err != nil {
			return hostdeploy.Source{}, "", err
		}
		source, err := s.Source(ctx, st, nil)
		return source, st.EffectiveEntrypoint(), err
	}
	r.Confined = s.confined
	r.OnEnded = s.requestEnded
	var err error
	if s.Requests, err = hostdeploy.New(r); err != nil {
		return nil, err
	}
	s.dill.Held, s.dill.Repository = s.Requests.AgentSourceHeld, s.repository
	s.git.Shared = s.sharedNames
	if d.Checks != "" {
		s.startChecks(d.Checks)
	}
	return s, nil
}

// confined is hostdeploy.Service.Confined.
func (s *Service) confined(ctx context.Context, name store.StackID) ([]secretfiles.Requirement, error) {
	stack, err := s.stacks.Get(name)
	if err != nil {
		return nil, err
	}
	grants, err := s.dill.ConfinedSecrets(ctx, stack.PklPath)
	if err != nil {
		return nil, err
	}
	out := make([]secretfiles.Requirement, len(grants))
	for i, g := range grants {
		out[i] = secretfiles.Requirement{Name: g.Name, UID: uint32(g.UID), GID: uint32(g.GID), Mode: fmt.Sprintf("%04o", g.Mode)}
	}
	return out, nil
}

// Hosts is where stacks deploy: Brine's own agent as hostdeploy.LocalHost, and
// paired hosts by their IDs. It is filled before anything is served.
type Hosts struct {
	Local agentapi.HostServiceClient
	// LocalOff, when set, says why stacks on this machine cannot deploy although
	// Local may be there. Their reads still work.
	LocalOff string
	// Paired is nil where no host can be paired.
	Paired hosts.Directory
}

// Client is hostdeploy.Directory.
func (h *Hosts) Client(id string) (agentapi.HostServiceClient, error) {
	switch {
	case id == hostdeploy.LocalHost && h.Local != nil:
		return h.Local, nil
	case id == hostdeploy.LocalHost || h.Paired == nil:
		return nil, hosts.ErrNotConnected
	}
	return h.Paired.Client(id)
}

// PairedOn reports whether stacks can deploy to paired hosts.
func (s *Service) PairedOn() bool { return s != nil && s.hosts.Paired != nil }

// LocalRuns reports whether Brine's own agent runs, though it may not deploy.
func (s *Service) LocalRuns() bool { return s != nil && s.hosts.Local != nil }

// LocalOn reports whether stacks on this machine deploy through Brine's own
// agent.
func (s *Service) LocalOn() bool { return s.LocalOff() == "" }

// LocalOff is why stacks on this machine cannot deploy, or "" when they can.
func (s *Service) LocalOff() string {
	switch {
	case s != nil && s.hosts.LocalOff != "":
		return s.hosts.LocalOff
	case s == nil || s.hosts.Local == nil:
		return "Brine's own agent is not running, so stacks on Brine's own host cannot deploy"
	}
	return ""
}

// Ready reports whether stacks can deploy to hosts at all.
func (s *Service) Ready() bool { return s.PairedOn() || s.LocalOn() }

// Host says which host deploys the stack, and whether it can deploy now. It is
// the one place that is decided: a paired host when the stack names one, else
// Brine's own agent.
func (s *Service) Host(stack *store.Stack) (string, bool) {
	if stack.Host != "" {
		return stack.Host, s.PairedOn()
	}
	if s.LocalOn() {
		return hostdeploy.LocalHost, true
	}
	return "", false
}

// Client reaches a host that deploys stacks, Brine's own agent included.
func (s *Service) Client(id string) (agentapi.HostServiceClient, error) {
	return s.Requests.Dir.Client(id)
}

// Records are the deploy records of the stack Brine has now by this name, not of
// a deleted one before it.
func (s *Service) Records(id store.StackID) ([]*hostdeploy.Record, error) {
	st, err := s.stacks.Get(id)
	if err != nil {
		return nil, err
	}
	return s.Requests.Store.ListSince(id, st.CreatedAt)
}

// Unsettled is hostdeploy.Unsettled for a stack. Records that cannot be read do
// not say that all is well.
func (s *Service) Unsettled(stack store.StackID) bool {
	records, err := s.Records(stack)
	return err != nil || hostdeploy.Unsettled(records)
}

// Unresolved reports whether a request the stack sent to its host is still
// unresolved. A reviewed record is not one: nothing was sent.
func (s *Service) Unresolved(stack store.StackID) (bool, error) {
	st, err := s.stacks.Get(stack)
	if err != nil {
		return false, err
	}
	rec, err := s.Requests.Store.UnresolvedSince(stack, st.CreatedAt)
	return rec != nil, err
}

// Hold keeps any request for the stack from being planned or sent until it is
// released.
func (s *Service) Hold(ctx context.Context, stack store.StackID) (func(), error) {
	return s.Requests.Hold(ctx, stack)
}

// Lock takes the stack's own lock, under which its source is read and changed.
func (s *Service) Lock(ctx context.Context, id store.StackID) (func(), error) {
	return s.dill.LockStackContext(ctx, id)
}

// Deployable says why the host cannot deploy now, or nil.
func (s *Service) Deployable(ctx context.Context, host string) error {
	if !s.Ready() {
		return hostdeploy.ErrNotDeployable
	}
	return s.Requests.Deployable(ctx, host)
}

// Following reports whether this process is still driving a request. One that is
// sending or running but is not driven here was left by an earlier process and
// needs its status read.
func (s *Service) Following(stack store.StackID, id string) bool {
	return s.Ready() && s.Requests.Follow(stack, id) != nil
}

// ---------------------------------------------------------------- what is sent

var (
	// ErrEngine means the recipe's engine names another engine than the
	// one its host reported, so nothing was sent.
	ErrEngine = hostdeploy.Named("engine_mismatch", hostdeploy.NewNotSent("the recipe's engine does not match the host's engine"))
	// ErrVariables means the stack's variables could not be read, so nothing was
	// sent.
	ErrVariables = hostdeploy.Named("variables_unavailable", hostdeploy.NewNotSent("the stack's variables are unavailable"))
	// ErrSource means the stack's files could not be read for the deploy.
	ErrSource = hostdeploy.Named("source_unavailable", hostdeploy.NewNotSent("the stack's source cannot be read"))
)

// EngineOf is the engine a paired host last reported: "docker", "podman" or
// "unknown" when it has not reported one since Brine started.
func EngineOf(host hosts.Host) string {
	switch host.Description.GetEngine().GetKind() {
	case agentapi.EngineKind_ENGINE_KIND_DOCKER:
		return "docker"
	case agentapi.EngineKind_ENGINE_KIND_PODMAN:
		return "podman"
	}
	return "unknown"
}

// EngineMismatch is whether a recipe is written for another engine than the one
// it would run on, and the engine it names. One that is not known, or a file
// that names none, does not mismatch.
func EngineMismatch(recipe, engine string) (declared string, mismatch bool) {
	declared = pkl.DeclaredEngine(recipe)
	return declared, engine != "unknown" && declared != "" && declared != engine
}

// EngineBlocked reports whether the recipe's engine names another engine
// than its host's, which refuses the actions that use the project.
func (s *Service) EngineBlocked(stack *store.Stack) bool {
	engine := s.engine
	if engine == "" {
		engine = "docker"
	}
	if stack.Host != "" {
		engine = "unknown"
		if s.PairedOn() {
			host, _ := s.hosts.Paired.Get(stack.Host)
			engine = EngineOf(host)
		}
	}
	recipe, _ := s.stacks.ReadPkl(stack.ID)
	_, mismatch := EngineMismatch(recipe, engine)
	return mismatch
}

// Variables are the stack's variables as a deploy sends them.
func (s *Service) Variables(stack store.StackID) (map[string]string, error) {
	if s.dill.Variables == nil {
		return map[string]string{}, nil
	}
	return s.dill.Variables.Effective(stack)
}

// Source is the stack's project as a deploy sends it. notes, when it is not nil,
// collects what the search for the project's files left out. The archive is made
// while the plan is, so they are there once the plan is.
func (s *Service) Source(ctx context.Context, stack *store.Stack, notes *[]string) (hostdeploy.Source, error) {
	if stack.Git == nil {
		return hostdeploy.Source{Kind: "workspace", Archive: s.workspaceArchive(stack, notes, nil)}, nil
	}
	repo, err := s.stacks.RepoDir(stack.ID)
	if err != nil {
		return hostdeploy.Source{}, err
	}
	rev, _ := s.git.ShortRef(ctx, repo)
	return hostdeploy.Source{Kind: "git", Revision: rev, Archive: func() (io.ReadCloser, error) {
		if id := stack.Git.Repository; id != "" && s.repos != nil {
			if err := s.repos.Settled(id); err != nil {
				return nil, err
			}
		}
		// The project is what Git tracks in the folder, and the files Brine's
		// editor wrote there that are not committed yet. A relative bind mount
		// keeps its data in the same folder, and that is never read or sent.
		files, err := s.git.TrackedFiles(ctx, repo, stack.Git.Folder)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			folder := stack.Git.Folder
			if folder == "" {
				folder = "the repository"
			}
			return nil, fmt.Errorf("no files are tracked by Git in %s", folder)
		}
		if err := s.git.Unfetched(ctx, repo, stack.Git.Folder); err != nil {
			return nil, err
		}
		// The editor's own files are listed strictly: one that cannot be opened is
		// a source that cannot be read. A link is left to the archive, which keeps
		// one that stays inside the folder and refuses the others.
		own, err := s.stacks.GitSourceFiles(stack.ID)
		if err != nil {
			return nil, err
		}
		// A tracked file deleted from the checkout is left out of the archive, so
		// the entrypoint is looked for on disk.
		if _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(stack.Git.Folder), filepath.FromSlash(stack.EffectiveEntrypoint()))); err != nil {
			return nil, missingEntrypoint(stack)
		}
		files = append(files, own...)
		modules, _, err := s.shared(ctx, stack, repo, files)
		if err != nil {
			return nil, err
		}
		return hostdeploy.ArchiveDir(repo, stack.Git.Folder, files, modules)
	}}, nil
}

// workspaceArchive reads the stack's files when it is called, strictly: one that
// cannot be opened, a link among them, is a source that cannot be read, not a
// file the deploy quietly lacks. changed are files to read as if they held this
// instead.
func (s *Service) workspaceArchive(stack *store.Stack, notes *[]string, changed map[string]string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		names, left, err := s.stacks.SourceReport(stack.ID)
		if err != nil {
			return nil, err
		}
		if notes != nil {
			*notes = append(*notes, left...)
		}
		if !slices.Contains(names, stack.EffectiveEntrypoint()) {
			return nil, missingEntrypoint(stack)
		}
		return hostdeploy.ArchiveFiles(names, func(n string) (string, error) {
			if content, ok := changed[n]; ok {
				return content, nil
			}
			return s.stacks.ReadSourceFile(stack.ID, n)
		})
	}
}

// missingEntrypoint is the source error of a stack whose entrypoint is not
// among its files: there is nothing to plan, so nothing is uploaded.
func missingEntrypoint(stack *store.Stack) error {
	return fmt.Errorf("its entrypoint %s is not among the stack's files", stack.EffectiveEntrypoint())
}
