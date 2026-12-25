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
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// States of a Record. A record is reviewed until Brine is about to send it,
// then sending. Once Dill has answered, State is recorded and Outcome is Dill's
// own word.
const (
	StateReviewed = "reviewed"
	StateSending  = "sending"
	StateRecorded = "recorded"
)

// Outcomes are Dill's words, copied as reported. An empty Outcome means Dill has
// not answered yet.
const (
	OutcomeRunning   = "running"
	OutcomeSucceeded = "succeeded"
	OutcomeDeclined  = "declined"
	OutcomeCancelled = "cancelled"
	OutcomeFailed    = "failed"
	OutcomeUnknown   = "unknown"
)

// ErrNotFound means there is no such record.
var ErrNotFound = errors.New("deploy record not found")

// ErrUnreadable means saved deploy state cannot be read. It blocks deploying:
// missing or unreadable state never enables a mutation.
var ErrUnreadable = errors.New("saved host deploy state is unreadable")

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
func NewRequestID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Record is everything Brine keeps about one deploy request. It holds no
// variable or secret value: Variables only as a digest, and the request without
// its variables.
type Record struct {
	Version   int       `json:"version"`
	RequestID string    `json:"request_id"`
	Stack     string    `json:"stack"`
	Host      string    `json:"host"`
	EngineID  string    `json:"engine_id"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// SentAt is when Brine started sending the request, after its review.
	// Records made before it was kept have none.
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
	// BackupJob is the stack's backup job when this deploy was planned.
	BackupJob string `json:"backup_job,omitempty"`
	// BindingsRevision is the revision of the stack\'s secret bindings at the
	// plan.
	BindingsRevision int64 `json:"bindings_revision,omitempty"`

	// Action is what the request does: up (also when empty, as older records),
	// stop or down. Fallback says why a stop or down was planned without the
	// project, and is empty when the project was used.
	Action   string `json:"action,omitempty"`
	Fallback string `json:"fallback,omitempty"`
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
	// characters of their ID. Records made before it was kept have none.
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
	// RollbackSupported is set for a deploy or update reviewed on a host whose
	// agent supports rollback, whether or not the request asks for it.
	RollbackSupported bool `json:"rollback_supported,omitempty"`
	// RootlessPodman is set when the host's engine was that at the review.
	RootlessPodman bool `json:"rootless_podman,omitempty"`
	// RemovalSupported is set for one that could delete expired snapshots, on a
	// host whose agent supports it, whether or not the request asks for it.
	RemovalSupported bool `json:"removal_supported,omitempty"`
	// DeleteDataSupported is set for a teardown reviewed on a host whose agent
	// can delete the stack's volumes, whether or not the request asks for it.
	DeleteDataSupported bool `json:"delete_data_supported,omitempty"`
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

	State   string `json:"state"`
	Outcome string `json:"outcome,omitempty"`
	Reason  string `json:"reason,omitempty"`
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

func (e *TakeOverError) Is(target error) bool { return target == ErrNeedsTakeOver }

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
	var req agentapi.DeployRequest
	return r.ActionName() == ActionUpdate && protojson.Unmarshal(r.Request, &req) == nil && req.GetPull() == agentapi.PullPolicy_PULL_POLICY_NEVER
}

// ActionName is the record's action, up for records made before there were others.
func (r *Record) ActionName() string {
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
	var req agentapi.DeployRequest
	if len(r.Request) == 0 || protojson.Unmarshal(r.Request, &req) != nil {
		return nil
	}
	return req.GetServices()
}

// Job is the job a job request runs, and whether it was asked to retry it; ""
// for another action or a request that cannot be read.
func (r *Record) Job() (name string, retry bool) {
	var req agentapi.DeployRequest
	if r.ActionName() != ActionJob || protojson.Unmarshal(r.Request, &req) != nil {
		return "", false
	}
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
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	// A request that was reviewed with an earlier key cannot be checked without
	// it, so a missing key beside records means they are unreadable. The one
	// shape that is safe is what a stop by labels used to leave: records that
	// were never checked with a key, because none carries a digest. Any record
	// that cannot be read, or that has a digest, keeps the store unreadable.
	if entries, err := os.ReadDir(s.dir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, ErrUnreadable
		}
	} else if len(entries) > 0 && !s.recordsNeedNoKey(entries) {
		return nil, ErrUnreadable
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(s.dir, ".key-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(key); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err == nil {
		err = syncDir(s.dir)
	}
	return key, err
}

func (s *Store) stackDir(stack string) (string, error) {
	if err := store.ValidateStackName(stack); err != nil {
		return "", err
	}
	return filepath.Join(s.dir, stack), nil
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
	dir, err := s.stackDir(r.Stack)
	if err != nil {
		return err
	}
	// A new plan is of a stack that is here again.
	if r.State == StateReviewed {
		_ = os.Remove(filepath.Join(dir, deletedMark))
	}
	r.Version = 1
	r.UpdatedAt = s.now().UTC()
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	// The key that later requests are checked with comes first, so that a record
	// without a recipe, such as a stop by labels, is never the only thing in a
	// store that then has no key. It is created while the store is empty, and
	// also for a store whose records all lack a digest, which a stop by labels
	// used to leave without a key (the repair in digestKey). Any other store with
	// records and no key is reported when a request needs it, not by saving the
	// record that finishes an operation.
	_, _ = s.digestKey()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".record-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	path := filepath.Join(dir, r.RequestID+".json")
	if err = os.Rename(name, path); err != nil {
		return err
	}
	s.forget(path)
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// Load reads one record.
func (s *Store) Load(stack, id string) (*Record, error) {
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
func (s *Store) read(path, stack, id string) (*Record, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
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
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var r Record
	if err := json.Unmarshal(data, &r); err != nil || r.Version != 1 || r.RequestID != id || r.Stack != stack {
		return nil, ErrUnreadable
	}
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

// Stamp changes whenever the stack's records do: each is written or removed
// under its folder. It is fs.ErrNotExist for a stack with none.
func (s *Store) Stamp(stack string) (time.Time, error) {
	dir, err := s.stackDir(stack)
	if err != nil {
		return time.Time{}, err
	}
	info, err := os.Stat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return time.Time{}, err
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	return info.ModTime(), nil
}

// List returns the stack's records, newest first. A record that cannot be read
// makes it an UnreadableError, since it may be the one that blocks the stack:
// only a caller that shows records may use those returned beside it.
func (s *Store) List(stack string) ([]*Record, error) {
	dir, err := s.stackDir(stack)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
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
			unreadable = append(unreadable, filepath.Join(filepath.Base(s.dir), stack, name))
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
func (s *Store) Unresolved(stack string) (*Record, error) {
	return s.UnresolvedSince(stack, time.Time{})
}

// UnresolvedSince is Unresolved for the stack made at since: a forgotten stack's
// request does not block a new one of the same name.
func (s *Store) UnresolvedSince(stack string, since time.Time) (*Record, error) {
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
	dir, err := s.stackDir(r.Stack)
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
func (s *Store) ListSince(stack string, since time.Time) ([]*Record, error) {
	all, err := s.List(stack)
	return slices.DeleteFunc(all, func(r *Record) bool { return r.CreatedAt.Before(since) }), err
}

// Deployed reports whether Brine has a record, made since the stack was, of a
// request that changed or may have changed it on host: anything sent.
func (s *Store) Deployed(stack, host string, since time.Time) (bool, error) {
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
func (s *Store) DeployedOrMayHave(stack, host string, since time.Time) (bool, error) {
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
// containers were there, such as the Teardown of a stack an older Brine
// deployed.
func (s *Store) DeployedLocally(stack string, since time.Time) (bool, error) {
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
func (s *Store) MadeLocally(stack string, since time.Time, volumes []string) ([]string, error) {
	all, err := s.ListSince(stack, since)
	if err != nil {
		return nil, err
	}
	var made []string
	for _, name := range volumes {
		if slices.ContainsFunc(all, func(r *Record) bool {
			return r.Host == LocalHost && r.State != StateReviewed && r.Outcome != OutcomeDeclined &&
				(IsDeploy(r.ActionName()) || r.ActionName() == ActionJob) &&
				!r.VolumesUnknown && !slices.Contains(r.TakeOverVolumes, name)
		}) {
			made = append(made, name)
		}
	}
	return made, nil
}

// Summary counts every stack's records and how many of them are unresolved. It
// fails if any record cannot be read, so a restore drill sees damaged state.
func (s *Store) Summary() (map[string][2]int, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	out := map[string][2]int{}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // the digest key
		}
		if !e.IsDir() || store.ValidateStackName(e.Name()) != nil {
			return nil, ErrUnreadable
		}
		all, err := s.List(e.Name())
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
		out[e.Name()] = n
	}
	return out, nil
}

// recordsNeedNoKey reports whether every saved record can be read and none
// carries a variables digest, so that none was reviewed with a key.
func (s *Store) recordsNeedNoKey(entries []os.DirEntry) bool {
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue // temporary files of an interrupted Save
		}
		if !e.IsDir() {
			return false
		}
		files, err := os.ReadDir(filepath.Join(s.dir, e.Name()))
		if err != nil {
			return false
		}
		for _, f := range files {
			if strings.HasPrefix(f.Name(), ".") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(s.dir, e.Name(), f.Name()))
			if err != nil || filepath.Ext(f.Name()) != ".json" {
				return false
			}
			var r struct {
				Version         int    `json:"version"`
				VariablesDigest string `json:"variables_digest"`
			}
			if json.Unmarshal(data, &r) != nil || r.Version != 1 || r.VariablesDigest != "" {
				return false
			}
		}
	}
	return true
}
