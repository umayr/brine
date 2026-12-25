package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"context"
	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// HostStacks runs an action of a stack whose target is a paired host. Run plans
// the action on the host and applies that plan in one call, through the same
// saved-before-sent, never-resent path as the review page. It returns a
// HostRun, never an error: a refusal names why nothing was sent.
type HostStacks interface {
	// confirm is the stack name a person typed, which a teardown needs.
	Run(r *http.Request, stack, actor, action, confirm string) HostRun
	// RunService plans and applies start, stop or restart for one service.
	RunService(r *http.Request, stack, actor, action, service string) HostRun
	// RunUp is Run for an up with rollback, or one that deletes the expired
	// snapshots it lists, or both. A host that cannot is refused.
	RunUp(r *http.Request, stack, actor string, rollback, removeSnapshots bool) HostRun
	// RunRecover plans and applies a recover with the caller's choice.
	RunRecover(r *http.Request, stack, actor string, choice hostdeploy.RecoverChoice) HostRun
	// RunRestore plans and applies the restore of one snapshot. confirm is the
	// stack name the caller typed, and pause turns Git auto-deploy off first.
	// Snapshots lists what the stack's host has saved; refused is as for
	// HostRun.
	RunRestore(r *http.Request, stack, actor, service, snapshot, confirm string, unrecorded, pause bool) HostRun
	// RunAcceptData runs services on data a restore left unknown.
	RunAcceptData(r *http.Request, stack, actor string, services []string, confirm string, mayBeWriting, fresh bool) HostRun
	Snapshots(r *http.Request, stack string) (list []HostSnapshot, refused string)
	// GoBack deploys again the earlier successful deploy with that request ID:
	// its files and images, never its data. pause turns Git auto-deploy off
	// first.
	GoBack(r *http.Request, stack, actor, earlier string, pause bool) HostRun
	// RunJob plans and runs one job of the stack. retry is the caller's explicit
	// word to start a job again whose last attempt has no known exit.
	RunJob(r *http.Request, stack, actor, job string, retry bool) HostRun
	// Plan asks the host what a deploy would change and saves nothing. plan is
	// the host's answer as it sent it; refused is as for HostRun.
	Plan(r *http.Request, stack, actor string) (plan json.RawMessage, refused, words string)
	// Remove takes down a stack on this machine before it is deleted. confirm is
	// the stack name the person typed; with it the down may run by labels when
	// the project cannot be used, and ByLabels says it did.
	Remove(r *http.Request, stack, actor, confirm string) HostRun
	// UpdatePull pulls an update's images and saves its plan; UpdateApply
	// applies the plan it saved. rollback makes that plan put the previous
	// containers back if it fails, and removeSnapshots delete the expired
	// snapshots it lists. refused is as for HostRun.
	UpdatePull(r *http.Request, stack, actor string, logins []engine.RegistryPullCredentials, rollback, removeSnapshots bool) (update HostUpdate, refused, words string)
	UpdateApply(r *http.Request, stack, actor, request string) HostRun
	// PlanUp plans a deploy as the stack's page would and saves it. SendPlan
	// sends that plan, or an update's, and returns once it is sent. Request is
	// one request of the stack, or nil when it has none of that ID, and Requests
	// are those that were sent, newest first. refused is as for HostRun.
	PlanUp(r *http.Request, stack, actor string) (plan HostPlan, refused, words string)
	SendPlan(r *http.Request, stack, actor, request string) (sent *HostRequest, refused, words string)
	Request(r *http.Request, stack, id string) (*HostRequest, error)
	Requests(r *http.Request, stack string) ([]HostRequest, error)
	// Hold keeps any request for the stack from being planned or sent until the
	// returned func is called.
	Hold(ctx context.Context, stack string) (func(), error)
	// Moving refuses a stack that is being moved to another host.
	Moving(stack string) error
	// Unresolved reports whether a request the stack sent to its host is still
	// unresolved. An error means the records could not be read.
	Unresolved(stack string) (bool, error)
}

// HostRun is the answer to one action. Refused is a fixed reason word and means
// nothing was sent; for secret files it goes on to name the secret and its fixed
// reason, never a value. Otherwise Outcome is "success", "failure" or "unknown".
type HostRun struct {
	Refused string
	// Words is what the stack page says of the refusal.
	Words     string
	Outcome   string
	Reason    string
	RequestID string
	// ByLabels means the stack's containers were found by their labels, because
	// its project could not be used.
	ByLabels bool
	// Jobs is what Dill reported for each job of a job run, as "name: state".
	Jobs []string
	// Output names each failed job and unready container of the request, with
	// the last lines it wrote. It is read for this answer and never stored.
	Output []string
	// Note is a fixed sentence about what a failed or unknown update left.
	Note string
	// Checks are those the host declined the request over.
	Checks []HostCheck
	// Snapshots is what Dill reported for each save, restore, expiry and
	// removal, such as "save db: saved" or "remove db <snapshot ID>: removed".
	Snapshots []string
}

// HostSnapshot is one saved snapshot of a stack's data, as the host recorded it.
type HostSnapshot struct {
	ID      string     `json:"id"`
	Service string     `json:"service"`
	State   string     `json:"state"`
	Kind    string     `json:"kind"`
	Created *time.Time `json:"created,omitempty"`
	ImageID string     `json:"image_id,omitempty"`
	// ImageMissing says the host no longer has that image, so the snapshot
	// cannot be restored. It is absent when the host's images were not read.
	ImageMissing *bool `json:"image_missing,omitempty"`
	// RemoveRequestID is the request that last tried to delete it.
	RemoveRequestID string `json:"remove_request_id,omitempty"`
}

// HostCheck is one of Dill's preflight checks, as the host reported it.
type HostCheck struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Service string `json:"service,omitempty"`
	Detail  string `json:"detail"`
	Remedy  string `json:"remedy,omitempty"`
}

// SetHostStacks installs the host stacks. Without it a host stack's lifecycle
// routes answer 409 and nothing runs on this machine instead.
func (s *Startup) SetHostStacks(hs HostStacks) { s.sh.hosts = hs }

// EnableLocalDeploys is startup-only, with SetHostStacks. A local stack's up,
// start, stop, restart, down and teardown, and its plan, then go through
// Brine's own agent with the same one-call plan then apply.
func (s *Startup) EnableLocalDeploys() { s.sh.localDeploys = true }

// SetLocalDeploysOff is startup-only: a local stack's actions are refused with
// reason, a fixed sentence, and nothing runs.
func (s *Startup) SetLocalDeploysOff(reason string) { s.sh.localDeploysOff = reason }

// hostTarget is the host a stack runs through: its paired host, or Brine's own
// agent for a stack on this machine. It is the one place the API decides that.
func (h *stackHandler) hostTarget(stack *store.Stack) string {
	if stack.Host != "" {
		return stack.Host
	}
	return hostdeploy.LocalHost
}

// refuseUnreachable answers when the stack's host cannot be reached from here:
// a paired host without hosts enabled, or a stack on this machine while its
// own agent cannot deploy. Nothing runs.
func (h *stackHandler) refuseUnreachable(w http.ResponseWriter, stack *store.Stack) bool {
	if stack.Host != "" {
		if h.hosts == nil {
			return refuseHostStack(w, stack)
		}
		return false
	}
	if h.hosts != nil && h.localDeploys && h.localDeploysOff == "" {
		return false
	}
	reason := h.localDeploysOff
	if reason == "" {
		reason = "Brine's own agent is not running, so stacks on Brine's own host cannot deploy"
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": reason + ". Nothing was run.", "code": "local_deploys_off"})
	return true
}

// hostLifecycle answers a lifecycle route for a host stack. The role, ownership
// and grant checks ran in the auth middleware before this handler, exactly as
// for a local stack, and the one-call plan then apply is the web page's.
func (h *stackHandler) hostLifecycle(w http.ResponseWriter, r *http.Request, stack *store.Stack, action string) {
	if h.refuseUnreachable(w, stack) {
		return
	}
	h.hostRun(w, r, stack, action, "")
}

// hostTeardown answers the teardown route for a host stack. The typed name was
// checked against the stack before this, and hostdeploy checks it again before
// anything is sent.
func (h *stackHandler) hostTeardown(w http.ResponseWriter, r *http.Request, stack *store.Stack, confirm string) {
	if h.refuseUnreachable(w, stack) {
		return
	}
	h.hostRun(w, r, stack, "teardown", confirm)
}

// restoreData puts one snapshot of a stack's data back. It needs the role a
// teardown needs and the stack's name typed, and nothing else starts it.
func (h *stackHandler) restoreData(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var in struct {
		Service  string `json:"service"`
		Snapshot string `json:"snapshot"`
		Confirm  string `json:"confirm"`
		// Unrecorded confirms a snapshot that no record of this stack saved.
		Unrecorded bool `json:"restore_unrecorded"`
		// Pause turns Git auto-deploy off first; on unless false.
		Pause *bool `json:"pause_auto_deploy"`
		// TakeOverVolumes confirms taking over these existing volumes.
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Service == "" || in.Snapshot == "" || dec.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" || in.Confirm != name {
		writeError(w, http.StatusConflict, "A restore requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitRun(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	r = confirmTakeOver(r, in.TakeOverVolumes)
	h.hostAnswer(w, r, "restore", func(r *http.Request) HostRun {
		return h.hosts.RunRestore(r, stack.Name, auth.Identity(r), in.Service, in.Snapshot, in.Confirm, in.Unrecorded, in.Pause == nil || *in.Pause)
	})
}

// snapshots lists what the stack's host has saved of its data.
func (h *stackHandler) snapshots(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	list, refused := h.hosts.Snapshots(r, stack.Name)
	if refused != "" {
		writeError(w, hostRefusalStatus(refused), fmt.Sprintf("the snapshots are unavailable (%s).", refused))
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// job runs one job of a stack, under the same role and grant checks as a deploy.
func (h *stackHandler) job(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var in struct {
		Job             string   `json:"job"`
		RetryJob        bool     `json:"retry_job"`
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Job == "" || len(in.Job) > hostdeploy.MaxJobName || dec.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	unlock, admitted := h.admitRun(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	r = confirmTakeOver(r, in.TakeOverVolumes)
	h.hostAnswer(w, r, "job", func(r *http.Request) HostRun {
		return h.hosts.RunJob(r, stack.Name, auth.Identity(r), in.Job, in.RetryJob)
	})
}

// hostRun plans the action on the stack's host and applies it in one call, and
// reports the answer as the local routes report theirs.
func (h *stackHandler) hostRun(w http.ResponseWriter, r *http.Request, stack *store.Stack, action, confirm string) {
	h.hostAnswer(w, r, action, func(r *http.Request) HostRun {
		return h.hosts.Run(r, stack.Name, auth.Identity(r), action, confirm)
	})
}

// hostAnswer makes one call that plans and applies, and writes its answer.
func (h *stackHandler) hostAnswer(w http.ResponseWriter, r *http.Request, action string, call func(*http.Request) HostRun) {
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	writeHostRun(w, action, call(r.WithContext(ctx)))
}

func writeHostRun(w http.ResponseWriter, action string, run HostRun) {
	if run.Refused != "" {
		writeError(w, hostRefusalStatus(run.Refused), refusalText(action+" was refused", run.Refused, run.Words, "No operation was started."))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "[brine] request %s\n", run.RequestID)
	for _, job := range run.Jobs {
		fmt.Fprintf(w, "[brine] job %s\n", job)
	}
	// Prefixed, so a line a container wrote is never read as one of Brine's.
	for _, line := range run.Output {
		fmt.Fprintf(w, "[brine] output %s\n", line)
	}
	if run.Note != "" {
		fmt.Fprintf(w, "[brine] %s\n", run.Note)
	}
	for _, line := range run.Snapshots {
		fmt.Fprintf(w, "[brine] %s\n", line)
	}
	for _, c := range run.Checks {
		if line, err := json.Marshal(c); err == nil {
			fmt.Fprintf(w, "[brine] check %s\n", line)
		}
	}
	switch run.Outcome {
	case "success":
		fmt.Fprintf(w, "\n[brine:done] %s complete\n", action)
	case "failure":
		fmt.Fprintf(w, "\n[brine:error] %s failed: %s\n", action, run.Reason)
	default:
		fmt.Fprintf(w, "\n[brine:unknown] %s outcome unknown: %s\n", action, run.Reason)
	}
}

// refusalText is a refusal's answer: its fixed code, what the stack page says of
// it, and what did not happen.
func refusalText(what, code, words, after string) string {
	if words != "" {
		words += " "
	}
	return what + " (" + code + "). " + words + after
}

func hostRefusalStatus(reason string) int {
	if strings.HasPrefix(reason, "host_refused") || strings.HasPrefix(reason, "host_not_ready") {
		return http.StatusServiceUnavailable
	}
	switch reason {
	case "owner_only":
		return http.StatusForbidden
	case "admission_denied":
		return http.StatusNotFound
	case "host_unavailable", "host_not_deployable":
		return http.StatusServiceUnavailable
	}
	return http.StatusConflict
}

// hostContainers lists the containers of a host stack from that host's engine,
// never this machine's, under the same role and grant checks as a local stack
// (the auth middleware ran before this). The host's own deadline and failure
// wording apply, as for ?host=. ok is false when the request was answered.
func (h *stackHandler) hostContainers(w http.ResponseWriter, r *http.Request, id string) (all []engine.ContainerInfo, rm *remote, ok bool) {
	if h.hostReads == nil {
		writeError(w, http.StatusConflict, "This stack deploys to a host, and hosts are not enabled here. Nothing was read from Brine's own host.")
		return nil, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	host, found := h.hostReads.dir.Get(id)
	if !found {
		writeError(w, http.StatusNotFound, "The stack's host is not paired")
		return nil, nil, false
	}
	rm = &remote{host: host, engine: h.hostReads.open(host.ID)}
	if err := h.hostReads.read(r.Context(), func(ctx context.Context) (err error) {
		all, err = rm.engine.ListContainers(ctx)
		return err
	}); err != nil {
		h.hostReads.readFailure(w, rm, "the containers", err)
		return nil, nil, false
	}
	return all, rm, true
}

// hostPlan answers GET /plan for a host stack with the host's own plan. Dill's
// local plan is service-shaped and a host's is resource-shaped (verbs on
// containers, networks and volumes, with raw field changes), so the host's is
// returned as it came, with the target named, rather than reshaped. Nothing is
// saved, so a review a person has open is left alone.
func (h *stackHandler) hostPlan(w http.ResponseWriter, r *http.Request, stack *store.Stack) {
	if h.refuseUnreachable(w, stack) {
		return
	}
	id := h.hostTarget(stack)
	ctx, cancel := httpx.Detached(r.Context(), h.deployTimeout)
	defer cancel()
	plan, refused, words := h.hosts.Plan(r.WithContext(ctx), stack.Name, auth.Identity(r))
	if refused != "" {
		writeError(w, hostRefusalStatus(refused), refusalText("plan was refused", refused, words, "No operation was started."))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Target string          `json:"target"`
		Host   string          `json:"host"`
		Action string          `json:"action"`
		Plan   json.RawMessage `json:"plan"`
	}{"host", id, "up", plan})
}

// acceptData runs services on data a restore left unknown, which may be partly
// restored. It needs what a restore needs, and may_be_writing where Brine
// cannot say that the restore command has ended.
func (h *stackHandler) acceptData(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	var in struct {
		Services        []string `json:"services"`
		Confirm         string   `json:"confirm"`
		MayBeWriting    bool     `json:"may_be_writing"`
		StartFresh      bool     `json:"start_fresh"`
		TakeOverVolumes []string `json:"take_over_volumes"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStackActionOptionsBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || len(in.Services) == 0 || slices.Contains(in.Services, "") || dec.Decode(&struct{}{}) != io.EOF {
		writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	name := chi.URLParam(r, "name")
	if name == "" || in.Confirm != name {
		writeError(w, http.StatusConflict, "Accepting data requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitRun(w, r, name)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.store.Get(name)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	r = confirmTakeOver(r, in.TakeOverVolumes)
	h.hostAnswer(w, r, "accept data", func(r *http.Request) HostRun {
		return h.hosts.RunAcceptData(r, stack.Name, auth.Identity(r), in.Services, in.Confirm, in.MayBeWriting, in.StartFresh)
	})
}
