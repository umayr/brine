package agenthost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

const testRun = "0123456789abcdef0123456789abcdef"

func (f *fakeDeployer) called(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jobCalls = append(f.jobCalls, call)
	return f.jobErr
}

func (f *fakeDeployer) Jobs(_ context.Context, stack string) (host.JobList, error) {
	if err := f.called("jobs " + stack); err != nil {
		return host.JobList{}, err
	}
	return f.jobList, nil
}

func (f *fakeDeployer) JobRuns(_ context.Context, stack, job string) ([]host.JobRunRecord, error) {
	if err := f.called("runs " + stack + " " + job); err != nil {
		return nil, err
	}
	return f.jobRuns, nil
}

func (f *fakeDeployer) JobLog(_ context.Context, stack, job, run string) (string, host.JobLogState, error) {
	if err := f.called("log " + stack + " " + job + " " + run); err != nil {
		return "", "", err
	}
	return f.jobLog, f.jobLogState, nil
}

func (f *fakeDeployer) StopJobRun(_ context.Context, stack, run, by string) error {
	return f.called("stop " + stack + " " + run + " " + by)
}

// jobCall makes one of the calls about jobs and gives what it refused with.
type jobCall func(context.Context, agentapi.HostServiceClient) (*agentapi.Refusal, error)

func jobCalls(stack, job, run, by string) map[string]jobCall {
	return map[string]jobCall{
		"ListJobs": func(ctx context.Context, c agentapi.HostServiceClient) (*agentapi.Refusal, error) {
			out, err := c.ListJobs(ctx, &agentapi.ListJobsRequest{Stack: stack})
			return out.GetRefusal(), err
		},
		"ListJobRuns": func(ctx context.Context, c agentapi.HostServiceClient) (*agentapi.Refusal, error) {
			out, err := c.ListJobRuns(ctx, &agentapi.ListJobRunsRequest{Stack: stack, Job: job})
			return out.GetRefusal(), err
		},
		"ReadJobLog": func(ctx context.Context, c agentapi.HostServiceClient) (*agentapi.Refusal, error) {
			out, err := c.ReadJobLog(ctx, &agentapi.ReadJobLogRequest{Stack: stack, Job: job, RunId: run})
			return out.GetRefusal(), err
		},
		"StopJobRun": func(ctx context.Context, c agentapi.HostServiceClient) (*agentapi.Refusal, error) {
			out, err := c.StopJobRun(ctx, &agentapi.StopJobRunRequest{Stack: stack, RunId: run, By: by})
			return out.GetRefusal(), err
		},
	}
}

func TestTheCallsAboutJobs(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	run := host.JobRunRecord{ID: testRun, Job: "backup", Cause: host.JobRunBySchedule, State: host.JobRunRunning, Asked: at}
	fake.jobList = host.JobList{Known: true, Jobs: []host.JobStatus{{Name: "backup", OnDeploy: host.JobWait, Timeout: time.Minute, Current: &run}}}
	fake.jobRuns = []host.JobRunRecord{run}
	fake.jobLog, fake.jobLogState = "made-up output \xff", host.JobLogCut

	jobs, err := c.ListJobs(t.Context(), &agentapi.ListJobsRequest{Stack: "web"})
	if err != nil || !jobs.GetJobs().GetKnown() || len(jobs.GetJobs().GetItems()) != 1 {
		t.Fatal(jobs, err)
	}
	job := jobs.GetJobs().GetItems()[0]
	if job.GetName() != "backup" || job.GetOnDeploy() != agentapi.JobOnDeploy_JOB_ON_DEPLOY_WAIT || job.GetTimeout().AsDuration() != time.Minute ||
		job.GetCurrent().GetState() != agentapi.JobRunState_JOB_RUN_STATE_RUNNING || job.GetLast() != nil || job.GetSucceeded() != nil || job.GetUsual() != nil {
		t.Fatal(job)
	}
	runs, err := c.ListJobRuns(t.Context(), &agentapi.ListJobRunsRequest{Stack: "web", Job: "backup"})
	if err != nil || len(runs.GetRuns().GetItems()) != 1 {
		t.Fatal(runs, err)
	}
	if got := runs.GetRuns().GetItems()[0]; got.GetId() != testRun || got.GetCause() != agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE ||
		!got.GetAsked().AsTime().Equal(at) || got.GetStarted() != nil || got.ExitCode != nil || got.GetLog() != agentapi.JobLogState_JOB_LOG_STATE_NONE {
		t.Fatal(got)
	}
	log, err := c.ReadJobLog(t.Context(), &agentapi.ReadJobLogRequest{Stack: "web", Job: "backup", RunId: testRun})
	if err != nil || log.GetLog().GetText() != "made-up output �" || log.GetLog().GetState() != agentapi.JobLogState_JOB_LOG_STATE_CUT {
		t.Fatal(log, err)
	}
	stopped, err := c.StopJobRun(t.Context(), &agentapi.StopJobRunRequest{Stack: "web", RunId: testRun, By: "made-up person"})
	if err != nil || stopped.GetRefusal() != nil {
		t.Fatal(stopped, err)
	}
	want := []string{"jobs web", "runs web backup", "log web backup " + testRun, "stop web " + testRun + " made-up person"}
	if !slices.Equal(fake.jobCalls, want) {
		t.Fatal(fake.jobCalls)
	}

	// Nothing kept is an empty answer, and not one that no up is recorded.
	fake.jobList, fake.jobRuns = host.JobList{}, nil
	jobs, err = c.ListJobs(t.Context(), &agentapi.ListJobsRequest{Stack: "unmanaged"})
	if err != nil || jobs.GetJobs() == nil || jobs.GetJobs().GetKnown() || len(jobs.GetJobs().GetItems()) != 0 {
		t.Fatal(jobs, err)
	}
	runs, err = c.ListJobRuns(t.Context(), &agentapi.ListJobRunsRequest{Stack: "unmanaged", Job: "backup"})
	if err != nil || runs.GetRuns() == nil || len(runs.GetRuns().GetItems()) != 0 {
		t.Fatal(runs, err)
	}
}

func TestTheCallsAboutJobsRefuseWrongInputs(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	long := strings.Repeat("a", 257)
	for _, tc := range []struct {
		stack, job, run, by string
		calls               []string
	}{
		{"", "backup", testRun, "me", []string{"ListJobs", "ListJobRuns", "ReadJobLog", "StopJobRun"}},
		{"../web", "backup", testRun, "me", []string{"ListJobs", "ListJobRuns", "ReadJobLog", "StopJobRun"}},
		{long, "backup", testRun, "me", []string{"ListJobs", "ListJobRuns", "ReadJobLog", "StopJobRun"}},
		{"web", "", testRun, "me", []string{"ListJobRuns", "ReadJobLog"}},
		{"web", long, testRun, "me", []string{"ListJobRuns", "ReadJobLog"}},
		{"web", "backup", "", "me", []string{"ReadJobLog", "StopJobRun"}},
		{"web", "backup", "../x", "me", []string{"ReadJobLog", "StopJobRun"}},
		{"web", "backup", testRun + "0", "me", []string{"ReadJobLog", "StopJobRun"}},
		{"web", "backup", testRun, "", []string{"StopJobRun"}},
		{"web", "backup", testRun, long[:201], []string{"StopJobRun"}},
	} {
		calls := jobCalls(tc.stack, tc.job, tc.run, tc.by)
		for _, name := range tc.calls {
			_, err := calls[name](t.Context(), c)
			wantReason(t, err, agentapi.ReasonInvalidArgument)
		}
	}
	if len(fake.jobCalls) != 0 {
		t.Fatal("Dill was asked: ", fake.jobCalls)
	}
	// The longest that is taken.
	for name, call := range jobCalls("web", long[:256], testRun, long[:200]) {
		if refusal, err := call(t.Context(), c); err != nil || refusal != nil {
			t.Error(name, refusal, err)
		}
	}
}

func TestTheCallsAboutJobsPassOnEveryReason(t *testing.T) {
	t.Parallel()
	c, fake, service, _ := deploying(t)
	calls := jobCalls("web", "backup", testRun, "me")
	for _, reason := range []host.Reason{
		host.ReasonNotFound, host.ReasonLogUnavailable, host.ReasonInvalidRequest, host.ReasonStateUnavailable,
		host.ReasonEngineUnavailable, host.ReasonEngineError, host.ReasonCancelled, host.ReasonTimeout, host.ReasonInternal,
		"a reason of a later Dill",
	} {
		fake.jobErr = &host.Error{Reason: reason, Detail: "made-up detail"}
		for name, call := range calls {
			refusal, err := call(t.Context(), c)
			if err != nil || refusal.GetReason() != string(reason) || refusal.GetDetail() != "made-up detail" {
				t.Errorf("%s of %s: %v %v", name, reason, refusal, err)
			}
		}
	}
	// What is not Dill's answer is a failed call, and says nothing of it.
	fake.jobErr = errors.New(planted)
	for _, call := range calls {
		_, err := call(t.Context(), c)
		wantReason(t, err, agentapi.ReasonInternal)
	}
	fake.jobErr = nil
	// They are answered while the agent stops.
	service.Shutdown(time.Second)
	for name, call := range calls {
		if refusal, err := call(t.Context(), c); err != nil || refusal != nil {
			t.Error(name, refusal, err)
		}
	}
}

func TestTheCallsAboutJobsNeedDill(t *testing.T) {
	t.Parallel()
	c, _, _ := connect(t)
	for _, call := range jobCalls("web", "backup", testRun, "me") {
		_, err := call(t.Context(), c)
		wantReason(t, err, agentapi.ReasonEngineUnavailable)
	}
	// A read-only host reads, and stops nothing.
	for method, read := range map[string]bool{
		agentapi.HostService_ListJobs_FullMethodName: true, agentapi.HostService_ListJobRuns_FullMethodName: true,
		agentapi.HostService_ReadJobLog_FullMethodName: false, agentapi.HostService_StopJobRun_FullMethodName: false,
	} {
		if !agentapi.Allowed(agentapi.Access_ACCESS_DEPLOY, method) || agentapi.Allowed(agentapi.Access_ACCESS_READ_ONLY, method) != read {
			t.Error(method)
		}
	}
}

func jobStartRequest(snapshot string) *agentapi.ApplyRequest {
	return &agentapi.ApplyRequest{RequestId: testRun, Digest: "digest-1", Request: &agentapi.DeployRequest{
		Action: agentapi.DeployAction_DEPLOY_ACTION_JOB_START, Stack: "web", JobName: "backup", RetryJob: true,
		Recipe: &agentapi.DeployRecipe{SnapshotId: snapshot, Entrypoint: "compose.pkl"}}}
}

func TestJobStartReachesDillWithAllOfIt(t *testing.T) {
	t.Parallel()
	for message, cause := range map[agentapi.JobRunCause]host.JobRunCause{
		agentapi.JobRunCause_JOB_RUN_CAUSE_UNSPECIFIED:  "",
		agentapi.JobRunCause_JOB_RUN_CAUSE_PERSON:       host.JobRunByPerson,
		agentapi.JobRunCause_JOB_RUN_CAUSE_SCHEDULE:     host.JobRunBySchedule,
		agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_DEPLOY: host.JobRunAfterDeploy,
		// Dill refuses it.
		agentapi.JobRunCause_JOB_RUN_CAUSE_AFTER_JOB: host.JobRunAfterJob,
	} {
		t.Run(message.String(), func(t *testing.T) {
			t.Parallel()
			c, fake, _, _ := deploying(t)
			uploaded, err := uploadSummed(t, c, "web", archive(t, [2]string{"compose.pkl", "x"}))
			if err != nil {
				t.Fatal(err)
			}
			in := jobStartRequest(uploaded.GetSnapshotId())
			in.StopRuns, in.Cause, in.Actor = []string{testRun, "another"}, message, "made-up person"
			fake.release <- host.Result{Outcome: host.OutcomeSucceeded}
			stream, err := c.Apply(t.Context(), in)
			if err != nil {
				t.Fatal(err)
			}
			for {
				answer, err := stream.Recv()
				if err != nil {
					t.Fatal(err)
				}
				if answer.GetResult() != nil {
					break
				}
			}
			got := fake.applied[0]
			if got.RequestID != testRun || got.Digest != "digest-1" || got.Request.Action != host.JobStart || got.Request.Stack != "web" ||
				got.Request.JobName != "backup" || !got.Request.RetryJob || got.Request.Recipe == nil || got.Request.Recipe.ShipBinds ||
				got.Cause != cause || got.Actor != "made-up person" || !slices.Equal(got.StopRuns, []string{testRun, "another"}) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestApplyRefusesACauseItDoesNotKnow(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	uploaded, err := uploadSummed(t, c, "web", archive(t, [2]string{"compose.pkl", "x"}))
	if err != nil {
		t.Fatal(err)
	}
	in := jobStartRequest(uploaded.GetSnapshotId())
	in.Cause = 99
	stream, err := c.Apply(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	_, err = stream.Recv()
	wantReason(t, err, agentapi.ReasonInvalidArgument)
	if len(fake.applied) != 0 {
		t.Fatal("Dill's Apply ran")
	}
}

// What holds a job back holds back its start: the agent stopping, and a data
// folder that the engine does not see.
func TestJobStartIsCheckedAsAJobIs(t *testing.T) {
	t.Parallel()
	for _, action := range []agentapi.DeployAction{agentapi.DeployAction_DEPLOY_ACTION_JOB, agentapi.DeployAction_DEPLOY_ACTION_JOB_START} {
		t.Run(action.String(), func(t *testing.T) {
			t.Parallel()
			c, fake, service, dir := deploying(t)
			uploaded, err := uploadSummed(t, c, "web", archive(t, [2]string{"compose.pkl", "x"}))
			if err != nil {
				t.Fatal(err)
			}
			in := jobStartRequest(uploaded.GetSnapshotId())
			in.Request.Action = action
			answered := func() (*agentapi.ApplyResponse, error) {
				stream, err := c.Apply(t.Context(), in)
				if err != nil {
					t.Fatal(err)
				}
				return stream.Recv()
			}

			const root = "/data/local-agent/stacks/web"
			service.OwnDataFolder, service.Self = true, "me"
			service.Engine = ownMounts{Engine: service.Engine, mounts: []engine.MountAttachment{{Source: "/var/lib/docker/volumes/brine-data/_data", Destination: "/data"}}}
			service.EnableDeploy(&Deploying{Deployer: unseenBinds{fake, root}, Snapshots: dir, BindRoot: func(string) (string, error) { return root, nil }})
			answer, err := answered()
			if err != nil || answer.GetRefusal().GetReason() != string(host.ReasonCheckFailed) {
				t.Fatal(answer, err)
			}

			service.OwnDataFolder = false
			service.Shutdown(time.Second)
			_, err = answered()
			wantReason(t, err, agentapi.ReasonBusy)
			if len(fake.applied) != 0 {
				t.Fatal("Dill's Apply ran")
			}
		})
	}
}

// unseenBinds plans a job that binds a file from root.
type unseenBinds struct {
	*fakeDeployer
	root string
}

func (u unseenBinds) Plan(ctx context.Context, r host.Request) (host.Plan, error) {
	plan, err := u.fakeDeployer.Plan(ctx, r)
	plan.Checks = []host.Check{{ID: host.CheckBindSource, Status: host.CheckPass, Resource: host.Resource{Kind: host.Bind, Name: u.root + "/html"}}}
	return plan, err
}

func TestPlanNamesTheRunsInTheWay(t *testing.T) {
	t.Parallel()
	c, fake, _, _ := deploying(t)
	fake.planRuns = []host.PlanRun{{Run: testRun, Job: "prepare", State: host.JobRunRunning, OnDeploy: host.JobAsk, Named: "report",
		About: []host.Resource{{Kind: host.Container, Name: "web_db", Service: "db"}}},
		{Run: "f" + testRun[1:], Job: "later", State: "new", OnDeploy: "new", Unstarted: true}}
	uploaded, err := uploadSummed(t, c, "web", archive(t, [2]string{"compose.pkl", "x"}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.Plan(t.Context(), &agentapi.PlanRequest{Request: jobStartRequest(uploaded.GetSnapshotId()).Request})
	if err != nil || len(out.GetPlan().GetRuns()) != 2 || out.GetPlan().GetAction() != "job_start" || out.GetPlan().GetCommands() == nil {
		t.Fatal(out, err)
	}
	first, second := out.GetPlan().GetRuns()[0], out.GetPlan().GetRuns()[1]
	if first.GetRun() != testRun || first.GetState() != agentapi.JobRunState_JOB_RUN_STATE_RUNNING || first.GetOnDeploy() != agentapi.JobOnDeploy_JOB_ON_DEPLOY_ASK ||
		first.GetNamed() != "report" || first.GetAbout()[0].GetService() != "db" {
		t.Fatal(first)
	}
	// What the agent does not know is not taken for something it does.
	if second.GetState() != agentapi.JobRunState_JOB_RUN_STATE_UNSPECIFIED || second.GetOnDeploy() != agentapi.JobOnDeploy_JOB_ON_DEPLOY_UNSPECIFIED || !second.GetUnstarted() {
		t.Fatal(second)
	}
}

// Every value of Dill's enums has one of the agent's.
func TestEveryJobValueHasAMessageValue(t *testing.T) {
	t.Parallel()
	check := func(name string, sent map[string]int32, values map[int32]string) {
		seen := map[int32]bool{}
		for of, value := range sent {
			if value == 0 || seen[value] {
				t.Error(name, of, value)
			}
			seen[value] = true
		}
		if len(seen) != len(values)-1 {
			t.Error(name, "has values of the message that nothing is sent as")
		}
	}
	numbers := func(m any) map[string]int32 {
		out := map[string]int32{}
		for it := reflect.ValueOf(m).MapRange(); it.Next(); {
			out[fmt.Sprint(it.Key())] = int32(it.Value().Int())
		}
		return out
	}
	check("on deploy", numbers(jobOnDeploys), agentapi.JobOnDeploy_name)
	check("state", numbers(jobRunStates), agentapi.JobRunState_name)
	check("cause", numbers(jobRunCauses), agentapi.JobRunCause_name)
	check("log", numbers(jobLogStates), agentapi.JobLogState_name)
}

// Every field of what Dill says of jobs has its counterpart in the messages. A
// new one fails here until it has.
func TestJobMessagesKeepEveryField(t *testing.T) {
	t.Parallel()
	keepsFields(t, func(r host.JobRunRecord) proto.Message { return jobRunMessage(r) })
	keepsFields(t, func(j host.JobStatus) proto.Message { return jobStatusMessage(j) })
	keepsFields(t, func(r host.PlanRun) proto.Message { return plannedRunMessage(r) })
	keepsFields(t, func(s host.JobSchedule) proto.Message {
		return cmp.Or(jobStatusMessage(host.JobStatus{Schedule: s}).Schedule, &agentapi.JobSchedule{})
	})
	keepsFields(t, func(s host.DeployedSave) proto.Message { return deployedSaveMessage(s) })
}

// keepsFields fills each field of T by itself, and holds that the message field
// of its name, and no other, then has something.
func keepsFields[T any](t *testing.T, message func(T) proto.Message) {
	t.Helper()
	var zero T
	of := reflect.TypeFor[T]()
	fields := message(zero).ProtoReflect().Descriptor().Fields()
	named := map[string]protoreflect.FieldDescriptor{}
	for i := range fields.Len() {
		named[strings.ReplaceAll(string(fields.Get(i).Name()), "_", "")] = fields.Get(i)
	}
	if of.NumField() != fields.Len() {
		t.Errorf("%s has %d fields and its message %d", of, of.NumField(), fields.Len())
	}
	for i := range of.NumField() {
		var value T
		fillJob(t, reflect.ValueOf(&value).Elem().Field(i))
		// An enum's zero is sent as something, so what changed is looked for.
		none, got := message(zero).ProtoReflect(), message(value).ProtoReflect()
		var changed []protoreflect.Name
		for n := range fields.Len() {
			if field := fields.Get(n); none.Has(field) != got.Has(field) || !none.Get(field).Equal(got.Get(field)) {
				changed = append(changed, field.Name())
			}
		}
		name := of.Field(i).Name
		if want := named[strings.ToLower(name)]; want == nil || !slices.Equal(changed, []protoreflect.Name{want.Name()}) {
			t.Errorf("%s.%s is not carried: %v", of, name, changed)
		}
	}
}

// fillJob gives v a value that is not its zero, one that Dill has where it is of
// an enum.
func fillJob(t *testing.T, v reflect.Value) {
	t.Helper()
	switch v.Interface().(type) {
	case host.JobOnDeploy:
		v.Set(reflect.ValueOf(host.JobWait))
		return
	case host.JobRunState:
		v.Set(reflect.ValueOf(host.JobRunFailed))
		return
	case host.JobRunCause:
		v.Set(reflect.ValueOf(host.JobRunByPerson))
		return
	case host.JobLogState:
		v.Set(reflect.ValueOf(host.JobLogKept))
		return
	case time.Time:
		v.Set(reflect.ValueOf(time.Unix(7, 0)))
		return
	case host.JobSchedule:
		v.Set(reflect.ValueOf(host.JobSchedule{At: "07:40"}))
		return
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(time.Second))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		// An exit code of 0 is one.
		if v.Elem().Kind() == reflect.Struct {
			fillJob(t, v.Elem().Field(0))
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	default:
		t.Fatal("cannot fill ", v.Type())
	}
}
