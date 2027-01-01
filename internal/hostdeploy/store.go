// Package hostdeploy deploys a stack to a paired host through its agent.
//
// Brine owns the pages and the record of what it asked for; Dill, on the host,
// owns planning, execution and the outcome. A request is saved before it is sent
// and is never sent again by Brine: after a lost connection the only call is
// Status. An outcome Dill reports as unknown stays unknown, and blocks the stack,
// until an operator acknowledges it.
package hostdeploy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// The words Dill has are its types, so that what a host answers is the word Brine
// compares and saves.
type (
	Action        = host.Action
	RecoverChoice = host.RecoverChoice
	Outcome       = host.Outcome
	Reason        = host.Reason
)

// Actions Brine can ask a host to run. Up is the default.
const (
	ActionUp              = host.Up
	ActionUpdate   Action = "update" // an up of freshly pulled images
	ActionStart           = host.Start
	ActionStop            = host.Stop
	ActionRestart         = host.Restart
	ActionDown            = host.Down
	ActionTeardown        = host.Teardown
	// ActionJob runs one job of the stack, and the jobs it says run before it,
	// and holds the stack until it has ended. A backup job is run so.
	ActionJob = host.Job
	// ActionJobStart starts the same and returns: the agent follows the run,
	// whose ID is the request's. The record's outcome is that of the start and
	// says nothing of how the job ends.
	ActionJobStart = host.JobStart
	// ActionRecover keeps the previous or the current containers of an update
	// that was interrupted. It needs no project.
	ActionRecover = host.Recover
	// ActionSave saves the data of the stack's services and changes nothing
	// else: see save.go. It is not a deploy. Only Brine's backup asks for it,
	// never a review.
	ActionSave = host.Save
)

// Dill's reasons that the pages act on.
const (
	ReasonUpdateInterrupted = host.ReasonUpdateInterrupted
	ReasonUnsupported       = host.ReasonUnsupported
	// ReasonDataUnknown is the refusal over a service whose data a restore left
	// unknown.
	ReasonDataUnknown = host.ReasonDataUnknown
)

// State is where a Record is with its host. A record is reviewed until Brine is
// about to send it, then sending. Once Dill has answered, State is recorded and
// Outcome is Dill's own word.
type State string

const (
	StateReviewed State = "reviewed"
	StateSending  State = "sending"
	StateRecorded State = "recorded"
)

// Outcomes are Dill's words, copied as reported. An empty Outcome means Dill has
// not answered yet.
const (
	OutcomeRunning   = host.OutcomeRunning
	OutcomeSucceeded = host.OutcomeSucceeded
	OutcomeDeclined  = host.OutcomeDeclined
	OutcomeCancelled = host.OutcomeCancelled
	OutcomeFailed    = host.OutcomeFailed
	OutcomeUnknown   = host.OutcomeUnknown
)

// ErrNotFound means there is no such record.
var ErrNotFound = NamedForAPI("review_replaced", errors.New("deploy record not found"))

// ErrUnreadable means saved deploy state cannot be read. It blocks deploying:
// missing or unreadable state never enables a mutation.
var ErrUnreadable = Named("deploy_state_unreadable", errors.New("saved host deploy state is unreadable"))

// UnreadableError names the files of a stack's records that cannot be read. It
// is ErrUnreadable; the records that can be read are returned beside it.
type UnreadableError struct{ Files []string }

func (e *UnreadableError) Error() string {
	return ErrUnreadable.Error() + ": " + strings.Join(e.Files, ", ")
}

func (e *UnreadableError) Unwrap() error { return ErrUnreadable }

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidRequestID reports whether id has the form Dill accepts.
func ValidRequestID(id string) bool { return requestIDPattern.MatchString(id) }

// NewRequestID returns a random request ID.
func NewRequestID() string {
	var b [16]byte
	rand.Read(b[:]) // never fails
	return hex.EncodeToString(b[:])
}

// Record is everything Brine keeps about one deploy request. It holds no
// variable or secret value: Variables only as a digest, and the request without
// its variables.
type Record struct {
	Version   int    `json:"version"`
	RequestID string `json:"request_id"`
	// Stack is the stack's name when the record was made, which is what the host
	// knows it by. StackID is the stack's: a record saved before stacks had IDs
	// has none, and its stack's is that name.
	Stack   string        `json:"stack"`
	StackID store.StackID `json:"stack_id,omitempty"`
	Host    string        `json:"host"`
	// HostName is what the host was called when the record was made, which a
	// later name does not change. Empty in older records.
	HostName  string    `json:"host_name,omitempty"`
	EngineID  string    `json:"engine_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// SentAt is when Brine started sending the request; nil before that.
	SentAt *time.Time `json:"sent_at,omitempty"`
	Actor  string     `json:"actor,omitempty"`
	// PlannedBy is who made the plan and ApprovedBy who sent it where a second
	// person was needed, both as auth.Who names them; PlannedBy may also be
	// AutomaticPlanner.
	PlannedBy  string `json:"planned_by,omitempty"`
	ApprovedBy string `json:"approved_by,omitempty"`
	// ChangedBy is who had changed what the plan reads since the last approved
	// deploy, and ReadAt when planning began to read it.
	ChangedBy []string  `json:"changed_by,omitempty"`
	ReadAt    time.Time `json:"read_at,omitzero"`
	// ByToken says a token of PlannedBy made the plan, so nobody may have read
	// what it deploys.
	ByToken bool `json:"planned_by_token,omitempty"`
	// AgentSource says the plan is of source an agent wrote and nobody had
	// applied a plan of, or that this was not known.
	AgentSource bool `json:"agent_source,omitempty"`
	// AppliedByPerson says a signed-in person sent the plan from the page that
	// showed it.
	AppliedByPerson bool `json:"applied_by_person,omitempty"`
	// Scheduled says that a job's schedule asked for the request.
	Scheduled bool `json:"scheduled,omitempty"`
	// NotStopped is PlanInput.NotStopped.
	NotStopped []string `json:"not_stopped,omitempty"`
	// BindingsRevision is the revision of the stack's secret bindings at the
	// plan.
	BindingsRevision int64 `json:"bindings_revision,omitempty"`

	// Action is what the request does: up (also when empty, as older records),
	// stop or down. Fallback says why a stop or down was planned without the
	// project, and is empty when the project was used.
	Action   Action   `json:"action,omitempty"`
	Fallback Fallback `json:"fallback,omitempty"`
	// NoRollback says why an automatic deploy that was to roll back does not.
	NoRollback string `json:"no_rollback,omitempty"`
	// NotDeployedByBrine marks a stop or down of a stack Brine never deployed. The
	// review says so; it asks for no confirmation.
	NotDeployedByBrine bool `json:"not_deployed_by_brine,omitempty"`

	// Source is where the project came from, "workspace" or "git", and Revision
	// is the Git commit when there is one.
	Source   string `json:"source"`
	Revision string `json:"revision,omitempty"`

	// GoBack names the deploy this one deploys again, with its source, revision
	// and images, and GoBackFrom is when that one ran.
	GoBack     string     `json:"go_back,omitempty"`
	GoBackFrom *time.Time `json:"go_back_from,omitempty"`

	SnapshotID    string `json:"snapshot_id"`
	ArchiveDigest string `json:"archive_digest"`
	// FilesDigest is Digests.Files of the project, empty in records made before
	// it was kept.
	FilesDigest string `json:"files_digest,omitempty"`
	// Request is the DeployRequest as protojson, without variable values.
	Request         json.RawMessage `json:"request"`
	VariablesDigest string          `json:"variables_digest"`
	// VariableDigests is the same digest of each variable alone, so that the
	// names of those that changed since can be said.
	VariableDigests map[string]string `json:"variable_digests,omitempty"`
	// Versions are the versions the plan's images say they are, by the first 12
	// characters of their ID, for those that say one.
	Versions map[string]string `json:"versions,omitempty"`
	// Plan is Dill's DeployPlan as protojson, kept to show and to send back.
	Plan json.RawMessage `json:"plan"`

	// SavedLogins names the registries whose saved login the host was to pull
	// with at the review.
	SavedLogins []string `json:"saved_logins,omitempty"`

	// TakeOver is set when the stack was found on the host without any record
	// of a deploy by Brine. Applying then needs the operator's explicit word.
	TakeOver bool `json:"take_over,omitempty"`
	// StackOnHost is set when this machine had containers of the stack as the
	// request was reviewed; paired hosts and older records have none.
	StackOnHost bool `json:"stack_on_host,omitempty"`
	// RootlessPodman is set when the host's engine was that at the review.
	RootlessPodman bool `json:"rootless_podman,omitempty"`
	// Why TakeOver is set: resources of the stack on the host, the volumes of
	// its name that hold data a deploy would use, or volumes that could not be
	// read. A record with none of them means resources.
	TakeOverResources bool `json:"take_over_resources,omitempty"`
	// TakeOverContainers is set when containers of the stack are on the host.
	TakeOverContainers bool     `json:"take_over_containers,omitempty"`
	TakeOverVolumes    []string `json:"take_over_volumes,omitempty"`
	VolumesUnknown     bool     `json:"volumes_unknown,omitempty"`
	// OtherVolumes are those of TakeOverVolumes that Dill did not make, each
	// with the Compose project that labelled it, or empty.
	OtherVolumes map[string]string `json:"other_volumes,omitempty"`

	State   State   `json:"state"`
	Outcome Outcome `json:"outcome,omitempty"`
	Reason  Reason  `json:"reason,omitempty"`
	// Result is Dill's last DeployResult as protojson.
	Result       json.RawMessage `json:"result,omitempty"`
	Acknowledged bool            `json:"acknowledged,omitempty"`
	// HostGone is set when the stack was moved off a host that was no longer
	// paired: the request can never be answered. Its outcome stays as it was.
	HostGone bool `json:"host_gone,omitempty"`
	// Fenced is set when the request was fenced: Dill will refuse it forever.
	Fenced bool `json:"fenced,omitempty"`
	// Base is the earlier deploy whose files and images a restore or an accept
	// runs.
	Base string `json:"base,omitempty"`
	// Unrecorded are the restored snapshots that no record of this stack saved.
	Unrecorded []Unrecorded `json:"unrecorded,omitempty"`
	// AfterSave is what each service whose save failed was doing when Brine
	// read the result; empty is not known. HostUnknown is whose data the host
	// called unknown after a restore or accept that did not succeed; nil means
	// it was not asked.
	AfterSave   map[string]string `json:"after_save,omitempty"`
	HostUnknown *[]Unknown        `json:"host_unknown,omitempty"`
	// HostRemovals is how the host listed, after this request, each snapshot
	// whose removal was failed or unknown by the records, by ID.
	HostRemovals map[string]string `json:"host_removals,omitempty"`
	// CancelRequestedAt is when an operator asked to cancel. The cancel may
	// still be running on the host; only Dill's record says what happened.
	CancelRequestedAt *time.Time `json:"cancel_requested_at,omitempty"`

	// Held are the runs that had Dill decline the request, as far as the host
	// said.
	Held []HeldRun `json:"held_runs,omitempty"`
	// Anyway is what the services said that the request went ahead over, and
	// Unasked that it asked none. NotNowSince is, on a request of automatic work
	// that was told not now, when such work was first told no.
	Anyway      []NotNow  `json:"anyway,omitempty"`
	Unasked     bool      `json:"unasked,omitempty"`
	NotNowSince time.Time `json:"not_now_since,omitzero"`
	// Waits marks a review that is applied once its runs have ended. WaitEnded
	// is why a wait ended without that, and ReplacedWait who had a review
	// waiting that this one replaced.
	Waits        *Wait  `json:"waits,omitempty"`
	WaitEnded    string `json:"wait_ended,omitempty"`
	ReplacedWait string `json:"replaced_wait,omitempty"`

	// decoded is set by the store, and shared by the copies of one version.
	decoded *decoded
}

// TakeOverError is ErrNeedsTakeOver with the volumes it is about, for a caller
// that has no review to read.
type TakeOverError struct {
	Volumes []string
	Unknown bool // whether the stack has volumes on the host could not be read
	// Containers says the host has containers of the stack too, which a
	// take-over covers as well.
	Containers bool
}

func (e *TakeOverError) Error() string {
	msg := ErrNeedsTakeOver.Error()
	if len(e.Volumes) > 0 {
		msg += "; volumes with existing data: " + strings.Join(e.Volumes, ", ")
	}
	if e.Unknown {
		msg += "; the volumes on the host could not be read"
	}
	return msg
}

func (e *TakeOverError) Unwrap() error { return ErrNeedsTakeOver }

// NeedsTakeOver is the refusal of a record that needs the take-over
// confirmation, or nil.
func (r *Record) NeedsTakeOver() error {
	if !r.TakeOver {
		return nil
	}
	return &TakeOverError{Volumes: r.TakeOverVolumes, Unknown: r.VolumesUnknown, Containers: r.TakeOverContainers}
}

// PulledFirst reports whether the record is an update whose images were pulled
// before it was planned.
func (r *Record) PulledFirst() bool {
	return r.ActionName() == ActionUpdate && r.peek().GetPull() == agentapi.PullPolicy_PULL_POLICY_NEVER
}

// Sent is when the request was sent, or made when that was not kept.
func (r *Record) Sent() time.Time {
	if r.SentAt != nil {
		return *r.SentAt
	}
	return r.CreatedAt
}

// ActionName is the record's action, up for records made before there were others.
func (r *Record) ActionName() Action {
	if r.Action == "" {
		return ActionUp
	}
	return r.Action
}

// Services are the services a start, stop or restart was limited to, as the
// saved request names them; none for the whole stack, another action, or a
// request that cannot be read.
func (r *Record) Services() []string {
	switch r.ActionName() {
	case ActionStart, ActionStop, ActionRestart:
	default:
		return nil
	}
	return slices.Clone(r.peek().GetServices())
}

// SavedNames are the services a save names, empty for a save of every one with a
// snapshot block and for another action.
func (r *Record) SavedNames() []string {
	if r.ActionName() != ActionSave {
		return nil
	}
	return r.peek().GetServices()
}

// Job is the job a job request runs, and whether it was asked to retry it; ""
// for another action or a request that cannot be read.
func (r *Record) Job() (name string, retry bool) {
	if !IsJob(r.ActionName()) {
		return "", false
	}
	req := r.peek()
	return req.GetJobName(), req.GetRetryJob()
}

// Final reports whether Dill gave an outcome that is not running. Such a record
// is never put back to running by a late answer.
func (r *Record) Final() bool {
	return r.State == StateRecorded && r.Outcome != OutcomeRunning && r.Outcome != ""
}

// Unresolved reports whether the record blocks the stack. A reviewed record
// does not: nothing was sent.
func (r *Record) Unresolved() bool {
	if r.HostGone {
		return false
	}
	switch r.State {
	case StateReviewed:
		return false
	case StateSending:
		return !r.Fenced
	}
	switch r.Outcome {
	case OutcomeRunning, "":
		return !r.Fenced
	case OutcomeUnknown:
		return !r.Acknowledged
	}
	return false
}

// Store keeps the records under <dir>/<stack>/<request id>.json.
type Store struct {
	dir   string
	keyMu sync.Mutex
	now   func() time.Time

	// cache holds each record as last read, by path, while its file is the same,
	// so that a page does not read and parse every record again.
	cacheMu sync.Mutex
	cache   map[string]cached
}

type cached struct {
	info os.FileInfo
	rec  Record
}

// NewStore returns a store rooted at dir, which is created on first use.
func NewStore(dir string) *Store { return &Store{dir: dir, now: time.Now} }

// Digest is a keyed digest of variable values, so what is saved beside a request
// cannot be used to guess short values. The key is made on first use and lives in
// the store, so it is backed up and restored with the requests it belongs to.
func (s *Store) Digest(v map[string]string) (string, error) {
	key, err := s.digestKey()
	if err != nil {
		return "", err
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := hmac.New(sha256.New, key)
	for _, k := range keys {
		fmt.Fprintf(h, "%d:%s%d:%s", len(k), k, len(v[k]), v[k])
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (s *Store) digestKey() ([]byte, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	path := filepath.Join(s.dir, ".digest-key")
	if key, err := os.ReadFile(path); err == nil {
		if len(key) != 32 {
			return nil, ErrUnreadable
		}
		return key, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	// A request that was reviewed with an earlier key cannot be checked without
	// it, so a missing key beside records means they are unreadable. A stack's
	// folder can come before its first record, for what its host notes there.
	stacks, err := s.Summary()
	if err != nil {
		return nil, ErrUnreadable
	}
	for _, records := range stacks {
		if records[0] > 0 {
			return nil, ErrUnreadable
		}
	}
	key := make([]byte, 32)
	rand.Read(key)
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	return key, ownerfile.Replace(path, key)
}

func (s *Store) stackDir(stack store.StackID) (string, error) {
	if err := store.ValidateStackID(stack); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, string(stack)), nil
}

// Save writes the record durably: the file and its folder are synced before it
// returns, so a request that was about to be sent is known after a crash.
func (s *Store) Save(r *Record) error {
	// A record is written as a request is sent and as it ends: no page that
	// reads after either is shown the engine from before.
	defer engine.Changing()()
	if !ValidRequestID(r.RequestID) {
		return errors.New("invalid request id")
	}
	dir, err := s.stackDir(r.StackID)
	if err != nil {
		return err
	}
	// A new plan is of a stack that is here again.
	if r.State == StateReviewed {
		_ = os.Remove(filepath.Join(dir, deletedMark))
	}
	r.Version = 1
	r.UpdatedAt = s.now().UTC()
	data, err := json.Marshal(r) // not indented, which took a third more here and in the cache
	if err != nil {
		return err
	}
	// The key comes before the first record, also one that needs none, such as a
	// stop by labels: it is not made beside records. A key that is lost or damaged
	// is reported when a request needs it, not by the record that finishes one.
	if _, err := s.digestKey(); err != nil && !errors.Is(err, ErrUnreadable) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, r.RequestID+".json")
	err = ownerfile.Replace(path, data)
	s.forget(path)
	return err
}

// Load reads one record.
func (s *Store) Load(stack store.StackID, id string) (*Record, error) {
	if !ValidRequestID(id) {
		return nil, ErrNotFound
	}
	dir, err := s.stackDir(stack)
	if err != nil {
		return nil, err
	}
	return s.read(filepath.Join(dir, id+".json"), stack, id)
}

// read returns a copy of the record, so a caller's changes stay its own. Fields
// are replaced by callers, never changed in place.
func (s *Store) read(path string, stack store.StackID, id string) (*Record, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	s.cacheMu.Lock()
	c, ok := s.cache[path]
	s.cacheMu.Unlock()
	if ok && os.SameFile(c.info, info) && c.info.ModTime().Equal(info.ModTime()) && c.info.Size() == info.Size() && c.info.Mode() == info.Mode() {
		return &c.rec, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil || r.Version != 1 || r.RequestID != id {
		return nil, ErrUnreadable
	}
	if r.StackID == "" {
		r.StackID = store.StackID(r.Stack)
	}
	if r.StackID != stack {
		return nil, ErrUnreadable
	}
	r.decoded = &decoded{request: r.Request, plan: r.Plan, result: r.Result}
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	if s.cache == nil {
		s.cache = map[string]cached{}
	}
	s.cache[path] = cached{info, r}
	return &r, nil
}

func (s *Store) forget(path string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	delete(s.cache, path)
}

// forgetStack drops the stack's records from the cache.
func (s *Store) forgetStack(dir string) {
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	maps.DeleteFunc(s.cache, func(path string, _ cached) bool { return filepath.Dir(path) == dir })
}

// Stamp changes whenever the stack's records do: each is written or removed
// under its folder. It is fs.ErrNotExist for a stack with none.
func (s *Store) Stamp(stack store.StackID) (time.Time, error) {
	dir, err := s.stackDir(stack)
	if err != nil {
		return time.Time{}, err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, err
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	return info.ModTime(), nil
}

// List returns the stack's records, newest first. A record that cannot be read
// makes it an UnreadableError, since it may be the one that blocks the stack:
// only a caller that shows records may use those returned beside it.
func (s *Store) List(stack store.StackID) ([]*Record, error) {
	dir, err := s.stackDir(stack)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	var out []*Record
	var unreadable []string
	for _, e := range entries {
		name := e.Name()
		if len(name) == 0 || name[0] == '.' {
			continue // temporary files of an interrupted Save
		}
		id := name[:len(name)-len(filepath.Ext(name))]
		var r *Record
		if filepath.Ext(name) == ".json" && ValidRequestID(id) {
			r, err = s.read(filepath.Join(dir, name), stack, id)
		}
		if r == nil || err != nil {
			unreadable = append(unreadable, filepath.Join(filepath.Base(s.dir), string(stack), name))
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if len(unreadable) > 0 {
		return out, &UnreadableError{unreadable}
	}
	return out, nil
}

// Unresolved returns the record that blocks the stack, or nil.
func (s *Store) Unresolved(stack store.StackID) (*Record, error) {
	return s.UnresolvedSince(stack, time.Time{})
}

// UnresolvedSince is Unresolved for the stack made at since: a forgotten stack's
// request does not block a new one of the same name.
func (s *Store) UnresolvedSince(stack store.StackID, since time.Time) (*Record, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		if r.Unresolved() {
			return r, nil
		}
	}
	return nil, nil
}

// Delete removes a record that was never sent.
func (s *Store) Delete(r *Record) error {
	if r.State != StateReviewed {
		return errors.New("only a reviewed record that was never sent can be removed")
	}
	dir, err := s.stackDir(r.StackID)
	if err != nil {
		return err
	}
	return s.remove(filepath.Join(dir, r.RequestID+".json"))
}

func (s *Store) remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.forget(path)
	return nil
}

// ListSince is List without the records made before since, which belong to a
// deleted stack of the same name.
func (s *Store) ListSince(stack store.StackID, since time.Time) ([]*Record, error) {
	all, err := s.List(stack)
	return slices.DeleteFunc(all, func(r *Record) bool { return r.CreatedAt.Before(since) }), err
}

// Deployed reports whether Brine has a record, made since the stack was, of a
// request that changed or may have changed it on host: anything sent.
func (s *Store) Deployed(stack store.StackID, host string, since time.Time) (bool, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return false, err
	}
	for _, r := range all {
		if r.Host == host && r.State != StateReviewed && IsDeploy(r.ActionName()) {
			return true, nil
		}
	}
	return false, nil
}

// DeployedOrMayHave is Deployed without the requests the host declined, which
// ran nothing there.
func (s *Store) DeployedOrMayHave(stack store.StackID, host string, since time.Time) (bool, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(all, func(r *Record) bool {
		return r.Host == host && r.State != StateReviewed && r.Outcome != OutcomeDeclined && IsDeploy(r.ActionName())
	}), nil
}

// DeployedLocally reports whether this machine has deployed the stack made at
// since: a deploy or update that succeeded, or any request sent while its
// containers were there.
func (s *Store) DeployedLocally(stack store.StackID, since time.Time) (bool, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(all, func(r *Record) bool {
		return r.Host == LocalHost && r.State != StateReviewed &&
			(r.StackOnHost || IsDeploy(r.ActionName()) && r.Outcome == OutcomeSucceeded)
	}), nil
}

// MadeLocally is those of volumes that were not on this machine when a deploy,
// update or job of the stack made at since was reviewed, one that was then sent
// and not declined. A review that could not read the volumes shows nothing.
func (s *Store) MadeLocally(stack store.StackID, since time.Time, volumes []string) ([]string, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return nil, err
	}
	var made []string
	for _, name := range volumes {
		if slices.ContainsFunc(all, func(r *Record) bool {
			return r.Host == LocalHost && r.State != StateReviewed && r.Outcome != OutcomeDeclined &&
				(IsDeploy(r.ActionName()) || IsJob(r.ActionName())) &&
				!r.VolumesUnknown && !slices.Contains(r.TakeOverVolumes, name)
		}) {
			made = append(made, name)
		}
	}
	return made, nil
}

// Summary counts every stack's records and how many of them are unresolved. It
// fails if any record cannot be read, so a restore drill sees damaged state.
func (s *Store) Summary() (map[store.StackID][2]int, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	out := map[store.StackID][2]int{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // the digest key
		}
		if !e.IsDir() || store.ValidateStackID(store.StackID(e.Name())) != nil {
			return nil, ErrUnreadable
		}
		all, err := s.List(store.StackID(e.Name()))
		if err != nil {
			return nil, err
		}
		n := [2]int{}
		for _, r := range all {
			n[0]++
			if r.Unresolved() {
				n[1]++
			}
		}
		out[store.StackID(e.Name())] = n
	}
	return out, nil
}
