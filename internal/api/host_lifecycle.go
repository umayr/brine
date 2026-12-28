package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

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

// hostTarget is the host a stack runs through: its paired host, or Brine's own
// agent for a stack on this machine. It is the one place the API decides that.
func (h *stackHandler) hostTarget(stack *store.Stack) string {
	if stack.Host != "" {
		return stack.Host
	}
	return hostdeploy.LocalHost
}

// refuseUnreachable answers for a stack on this machine while Brine's own agent
// cannot deploy. Nothing runs.
func (h *API) refuseUnreachable(w http.ResponseWriter, stack *store.Stack) bool {
	if stack.Host != "" || h.LocalOff == "" {
		return false
	}
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": h.LocalOff + ". Nothing was run.", "code": "local_deploys_off"})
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
	id, ok := h.stackAt(w, name)
	if !ok {
		return
	}
	if name == "" || in.Confirm != name {
		writeError(w, http.StatusConflict, "A restore requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	writeHostRun(w, "restore", h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		return h.Deploys.Restore(ctx, stack.ID, by, in.Service, in.Snapshot, in.Confirm, in.Unrecorded, in.Pause == nil || *in.Pause, in.TakeOverVolumes...)
	}))
}

// snapshots lists what the stack's host has saved of its data.
func (h *stackHandler) snapshots(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	name := chi.URLParam(r, "name")
	id, ok := h.stackAt(w, name)
	if !ok {
		return
	}
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	unavailable := func(code string) {
		writeError(w, hostRefusalStatus(code), fmt.Sprintf("the snapshots are unavailable (%s).", code))
	}
	if !h.Deploys.Ready() {
		unavailable("host_not_deployable")
		return
	}
	items, images, err := h.Deploys.SavedData(r.Context(), stack.ID)
	if err != nil {
		unavailable(h.Deploys.ReasonInFull(err))
		return
	}
	writeJSON(w, http.StatusOK, snapshotsShown(items, images))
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
	id, ok := h.stackAt(w, name)
	if !ok {
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	var last *hostdeploy.Record
	var refusal error
	run := h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		out, err := h.Deploys.Job(ctx, stack.ID, by, in.Job, in.RetryJob, in.TakeOverVolumes...)
		last, refusal = out.Record, err
		return out, err
	})
	// The two refusals a caller can act on have words of their own.
	switch {
	case run.Refused == "":
	case hostdeploy.NeedsRetry(refusal, in.Job):
		run.Refused = "job_retry_required"
	case hostdeploy.UnknownJob(refusal):
		run.Refused = "unknown_job"
	}
	if run.Refused == "" && last != nil {
		run.Jobs = jobsRun(last)
	}
	writeHostRun(w, "job", run)
}

// hostRun plans the action on the stack's host and applies it in one call, and
// reports the answer as the local routes report theirs.
func (h *stackHandler) hostRun(w http.ResponseWriter, r *http.Request, stack *store.Stack, action, confirm string) {
	writeHostRun(w, action, h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		return h.Deploys.Run(ctx, stack.ID, by, hostdeploy.Action(action), confirm, nil)
	}))
}

func writeHostRun(w http.ResponseWriter, action string, run HostRun) {
	if run.Refused != "" {
		refuse(w, action, run.Refused, run.Words, noOperation)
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

// noOperation ends the answer of most refusals.
const noOperation = "No operation was started."

// refuse answers that what was refused for the reason code: nothing was sent.
func refuse(w http.ResponseWriter, what, code, words, after string) {
	writeError(w, hostRefusalStatus(code), refusalText(what+" was refused", code, words, after))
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
	if h.paired == nil {
		writeError(w, http.StatusConflict, "This stack deploys to a host, and hosts are not enabled here. Nothing was read from Brine's own host.")
		return nil, nil, false
	}
	w.Header().Set("Cache-Control", "no-store")
	host, found := h.paired.dir.Get(id)
	if !found {
		writeError(w, http.StatusNotFound, "The stack's host is not paired")
		return nil, nil, false
	}
	rm = &remote{host: host, engine: h.paired.open(host.ID)}
	if err := h.paired.read(r.Context(), func(ctx context.Context) (err error) {
		all, err = rm.engine.ListContainers(ctx)
		return err
	}); err != nil {
		h.paired.readFailure(w, rm, "the containers", err)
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
	if !h.Deploys.Ready() {
		refuse(w, "plan", "host_not_deployable", "", noOperation)
		return
	}
	ctx, cancel := httpx.Detached(r.Context(), h.DeployTimeout)
	defer cancel()
	out, err := h.Deploys.Plan(ctx, stack.ID, apiActor(r), hostdeploy.ActionUp)
	if err != nil {
		h.refuseFor(w, "plan", stack.ID, noOperation, err)
		return
	}
	var plan *agentapi.DeployPlan
	if out.Record != nil && len(out.Record.Plan) > 0 {
		plan, err = hostdeploy.PlanOf(out.Record)
	}
	if plan == nil || err != nil {
		refuse(w, "plan", "plan_refused", "", noOperation)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Target string          `json:"target"`
		Host   string          `json:"host"`
		Action string          `json:"action"`
		Plan   json.RawMessage `json:"plan"`
	}{"host", h.hostTarget(stack), "up", planShown(ctx, out.Record.Plan, plan)})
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
	id, ok := h.stackAt(w, name)
	if !ok {
		return
	}
	if name == "" || in.Confirm != name {
		writeError(w, http.StatusConflict, "Accepting data requires exact stack-name confirmation; no operation started")
		return
	}
	unlock, admitted := h.admitRun(w, r, id)
	if !admitted {
		return
	}
	defer unlock()
	stack, err := h.Stacks.Get(id)
	if err != nil {
		writeStackLookupError(w, name, err)
		return
	}
	if h.refuseUnreachable(w, stack) {
		return
	}
	writeHostRun(w, "accept data", h.run(r, stack.ID, func(ctx context.Context, by string) (hostdeploy.AutomateResult, error) {
		return h.Deploys.Accept(ctx, stack.ID, by, in.Services, in.Confirm, in.MayBeWriting, in.StartFresh, in.TakeOverVolumes...)
	}))
}
