package deploys

// The agent's messages about jobs as Dill's own types: the one place Brine reads
// them. Brine's agent is of its own release, so a value that is not listed here
// is one Dill itself did not know how to send.

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

var (
	jobRunStates = map[agentapi.JobRunState]host.JobRunState{
		agentapi.JobRunState_JOB_RUN_STATE_WAITING:   host.JobRunWaiting,
		agentapi.JobRunState_JOB_RUN_STATE_RUNNING:   host.JobRunRunning,
		agentapi.JobRunState_JOB_RUN_STATE_SUCCEEDED: host.JobRunSucceeded,
		agentapi.JobRunState_JOB_RUN_STATE_FAILED:    host.JobRunFailed,
		agentapi.JobRunState_JOB_RUN_STATE_STOPPED:   host.JobRunStopped,
		agentapi.JobRunState_JOB_RUN_STATE_UNKNOWN:   host.JobRunUnknown,
	}
	// Unspecified is not in these two, and reads as nothing said.
	jobRunCauses = map[agentapi.JobRunCause]host.JobRunCause{
		agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON:       host.JobRunByPerson,
		agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE:     host.JobRunBySchedule,
		agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_JOB:    host.JobRunAfterJob,
		agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY: host.JobRunAfterDeploy,
	}
	jobOnDeploys = map[agentapi.JobOnDeploy]host.JobOnDeploy{
		agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK:     host.JobAsk,
		agentapi.JobOnDeploy_JOB_ON_DEPLOY_RESTART: host.JobRestart,
		agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT:    host.JobWait,
	}
	jobLogStates = map[agentapi.JobLogState]host.JobLogState{
		agentapi.JobLogState_JOB_LOG_STATE_NONE:        host.JobLogNone,
		agentapi.JobLogState_JOB_LOG_STATE_KEPT:        host.JobLogKept,
		agentapi.JobLogState_JOB_LOG_STATE_CUT:         host.JobLogCut,
		agentapi.JobLogState_JOB_LOG_STATE_UNAVAILABLE: host.JobLogUnavailable,
	}
)

// logState is unavailable where the agent did not say, as none would read as a
// run that wrote nothing.
func logState(s agentapi.JobLogState) host.JobLogState {
	if state, ok := jobLogStates[s]; ok {
		return state
	}
	return host.JobLogUnavailable
}

// runRecord refuses a run without a state: it would read as one that has ended.
func runRecord(m *agentapi.JobRun) (host.JobRunRecord, error) {
	state, ok := jobRunStates[m.GetState()]
	if !ok {
		return host.JobRunRecord{}, ErrRunUnreadable
	}
	out := host.JobRunRecord{
		ID: m.GetId(), Job: m.GetJob(), Cause: jobRunCauses[m.GetCause()], Actor: m.GetActor(), State: state,
		Reason: host.Reason(m.GetReason()), About: jobResource(m.GetAbout()), Detail: m.GetDetail(), Deploy: m.GetDeploy(),
		Attempt: int(m.GetAttempt()), Attempts: int(m.GetAttempts()),
		Asked: jobTime(m.GetAsked()), Started: jobTime(m.GetStarted()), Ended: jobTime(m.GetEnded()),
		Container: m.GetContainer(), WaitsFor: jobResource(m.GetWaitsFor()),
		StoppedBy: m.GetStoppedBy(), StoppedByDeploy: m.GetStoppedByDeploy(),
		ReplacementDue: m.GetReplacementDue(), Replacement: m.GetReplacement(), Log: logState(m.GetLog()),
	}
	if m.ExitCode != nil {
		out.ExitCode = new(int(m.GetExitCode()))
	}
	return out, nil
}

func runRecords(messages []*agentapi.JobRun) ([]host.JobRunRecord, error) {
	out := make([]host.JobRunRecord, 0, len(messages))
	for _, m := range messages {
		record, err := runRecord(m)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	return out, nil
}

func jobList(m *agentapi.Jobs) (host.JobList, error) {
	out := host.JobList{Known: m.GetKnown()}
	for _, j := range m.GetItems() {
		status := host.JobStatus{
			Name: j.GetName(), Manual: j.GetManual(), OnDeploy: jobOnDeploys[j.GetOnDeploy()], Timeout: j.GetTimeout().AsDuration(),
			Succeeded: jobTime(j.GetSucceeded()), Usual: j.GetUsual().AsDuration(),
			Skipped: int(j.GetSkipped()), SkippedAt: jobTime(j.GetSkippedAt()), Removed: j.GetRemoved(),
		}
		var err error
		if status.Schedule, err = jobSchedule(j.GetSchedule()); err != nil {
			return host.JobList{}, err
		}
		if status.Current, err = optionalRun(j.GetCurrent()); err != nil {
			return host.JobList{}, err
		}
		if status.Last, err = optionalRun(j.GetLast()); err != nil {
			return host.JobList{}, err
		}
		out.Jobs = append(out.Jobs, status)
	}
	for _, s := range m.GetSaves() {
		schedule, err := jobSchedule(s.GetSchedule())
		if err != nil {
			return host.JobList{}, err
		}
		out.Saves = append(out.Saves, host.DeployedSave{Service: s.GetService(), Schedule: schedule, WhileRunning: s.GetWhileRunning()})
	}
	return out, nil
}

// jobSchedule refuses a schedule that no recipe can say: none would read as a
// job or a save that does not run by itself.
func jobSchedule(m *agentapi.JobSchedule) (host.JobSchedule, error) {
	if m == nil {
		return host.JobSchedule{}, nil
	}
	out := host.JobSchedule{Every: m.GetEvery().AsDuration(), At: m.GetAt(), Day: m.GetDay(), Zone: m.GetZone()}
	if err := out.Check(); err != nil {
		return host.JobSchedule{}, fmt.Errorf("%w: its schedule: %w", ErrRunUnreadable, err)
	}
	return out, nil
}

func optionalRun(m *agentapi.JobRun) (*host.JobRunRecord, error) {
	if m == nil {
		return nil, nil
	}
	record, err := runRecord(m)
	if err != nil {
		return nil, err
	}
	return &record, nil
}

func jobResource(m *agentapi.DeployResource) *host.Resource {
	if m == nil {
		return nil
	}
	return &host.Resource{Kind: host.ResourceKind(m.GetKind()), Name: m.GetName(), Service: m.GetService()}
}

// jobTime is zero where the message has none, not the epoch.
func jobTime(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}
