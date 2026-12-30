package agentapi

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func fullMethods() []string {
	var out []string
	services := File_internal_agentapi_agent_proto.Services()
	for i := range services.Len() {
		methods := services.Get(i).Methods()
		for j := range methods.Len() {
			out = append(out, fmt.Sprintf("/%s/%s", services.Get(i).FullName(), methods.Get(j).Name()))
		}
	}
	return out
}

func TestEveryCallDeclaresItsAccess(t *testing.T) {
	methods := fullMethods()
	if len(methods) == 0 || len(methods) != len(requiredAccess) {
		t.Fatalf("%d calls defined, %d classified", len(methods), len(requiredAccess))
	}
	for _, m := range methods {
		if _, ok := requiredAccess[m]; !ok {
			t.Errorf("%s has no declared access", m)
		}
	}
}

func TestReadOnlyAgentRefusesEveryChange(t *testing.T) {
	changes := map[string]bool{
		HostService_ChangeContainerState_FullMethodName: true,
		HostService_UploadProject_FullMethodName:        true,
		HostService_Plan_FullMethodName:                 true,
		HostService_PlanDraft_FullMethodName:            true,
		HostService_RemoveSnapshot_FullMethodName:       true,
		HostService_Cancel_FullMethodName:               true,
		HostService_Apply_FullMethodName:                true,
		HostService_Fence_FullMethodName:                true,
		HostService_Acknowledge_FullMethodName:          true,
		HostService_SecretRequirements_FullMethodName:   true,
		HostService_SecretStatus_FullMethodName:         true,
		HostService_WriteSecret_FullMethodName:          true,
		HostService_RemoveSecret_FullMethodName:         true,
		HostService_PullImage_FullMethodName:            true,
		HostService_RemoveImage_FullMethodName:          true,
		HostService_RemoveKeptContainers_FullMethodName: true,
		HostService_CheckImageUpdate_FullMethodName:     true,
		HostService_RemoveUnusedImage_FullMethodName:    true,
		HostService_CheckRegistryLogin_FullMethodName:   true,
		HostService_CheckImageVersions_FullMethodName:   true,
		HostService_Console_FullMethodName:              true,
		HostService_CreateNetwork_FullMethodName:        true,
		HostService_RemoveNetwork_FullMethodName:        true,
		HostService_SurveyMove_FullMethodName:           true,
		HostService_CheckMoveTarget_FullMethodName:      true,
		HostService_MarkMove_FullMethodName:             true,
		HostService_MoveStatus_FullMethodName:           true,
		HostService_ReadMoveData_FullMethodName:         true,
		HostService_WriteMoveData_FullMethodName:        true,
		HostService_VerifyMoveData_FullMethodName:       true,
		HostService_FinishMove_FullMethodName:           true,
		HostService_CancelMove_FullMethodName:           true,
		// These change nothing, but their answers hold a stack's data.
		HostService_ListFilePlaces_FullMethodName: true,
		HostService_ListFiles_FullMethodName:      true,
		HostService_ReadFiles_FullMethodName:      true,
		HostService_CheckStorage_FullMethodName:   true,
		// Their answers hold what an app printed as it was deployed, or as a job.
		HostService_FailedOutput_FullMethodName: true,
		HostService_ReadJobLog_FullMethodName:   true,
		HostService_StopJobRun_FullMethodName:   true,
		// They change nothing, but their answers hold environment values.
		HostService_DescribeProjects_FullMethodName: true,
	}
	for _, m := range fullMethods() {
		if got := Allowed(Access_ACCESS_READ_ONLY, m); got == changes[m] {
			t.Errorf("read-only access to %s = %v", m, got)
		}
		if !Allowed(Access_ACCESS_DEPLOY, m) {
			t.Errorf("deploy access refused %s", m)
		}
		for _, a := range []Access{Access_ACCESS_UNSPECIFIED, Access(99)} {
			if Allowed(a, m) {
				t.Errorf("access %v allowed %s", a, m)
			}
		}
	}
	if Allowed(Access_ACCESS_DEPLOY, "/brine.agent.v1.HostService/Unknown") {
		t.Error("an unknown call was allowed")
	}
}

// An agent that cannot read a value must not look like one reporting zero.
func TestUnknownSurvivesTheWire(t *testing.T) {
	roundTrip := func(in, out proto.Message) {
		t.Helper()
		raw, err := proto.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if err := proto.Unmarshal(raw, out); err != nil {
			t.Fatal(err)
		}
	}
	var known, unknown Container
	roundTrip(&Container{RestartCount: proto.Uint64(0)}, &known)
	roundTrip(&Container{}, &unknown)
	if known.RestartCount == nil || *known.RestartCount != 0 || unknown.RestartCount != nil {
		t.Fatal("zero and unknown restart counts are not distinct")
	}
	var read, unread ListResourcesResponse
	roundTrip(&ListResourcesResponse{Volumes: &Volumes{}}, &read)
	roundTrip(&ListResourcesResponse{}, &unread)
	if read.Volumes == nil || unread.Volumes != nil {
		t.Fatal("an empty list and an unread list are not distinct")
	}
	var sample StreamHostMetricsResponse
	roundTrip(&StreamHostMetricsResponse{LoadPerCore: proto.Float64(0)}, &sample)
	if sample.LoadPerCore == nil || sample.CpuUsedRatio != nil || sample.EngineDisk != nil {
		t.Fatal("metrics lost the difference between zero and unknown")
	}
}

// No message may gain a field that carries environment values, but the one an
// owner asks for to bring a running app in.
func TestNoEnvironmentValues(t *testing.T) {
	messages := File_internal_agentapi_agent_proto.Messages()
	for i := range messages.Len() {
		fields := messages.Get(i).Fields()
		for j := range fields.Len() {
			f := fields.Get(j)
			if f.FullName() == "brine.agent.v1.DescribeProjectResponse.environment" {
				continue
			}
			if strings.Contains(string(f.Name()), "env") && (f.Name() != "environment_names" || f.Kind() != protoreflect.StringKind || f.IsMap()) {
				t.Errorf("%s may carry environment values", f.FullName())
			}
		}
	}
}

func TestReasonsSurviveTheWire(t *testing.T) {
	for reason, code := range reasonCodes {
		err := status.FromProto(status.Convert(NewError(reason, "detail for logs")).Proto()).Err()
		if got := ReasonOf(err); got != reason || status.Code(err) != code {
			t.Errorf("%s arrived as %s with %s", reason, got, status.Code(err))
		}
	}
}

// Brine must not act on a reason it does not know, or on one from elsewhere.
func TestUnrecognisedErrorsHaveNoReason(t *testing.T) {
	foreign := func(domain, reason string) error {
		st, err := status.New(codes.NotFound, "x").WithDetails(&errdetails.ErrorInfo{Domain: domain, Reason: reason})
		if err != nil {
			t.Fatal(err)
		}
		return st.Err()
	}
	for name, err := range map[string]error{
		"nil":            nil,
		"plain":          errors.New("connection reset"),
		"no details":     status.Error(codes.NotFound, "x"),
		"new reason":     foreign(errorDomain, "FROM_A_NEWER_AGENT"),
		"another domain": foreign("example.test", string(ReasonNotFound)),
		"made up here":   NewError("NOT_DEFINED", "x"),
	} {
		if got := ReasonOf(err); got != ReasonUnknown {
			t.Errorf("%s: reason = %q", name, got)
		}
	}
}

func TestOlder(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v0.9.0", "v0.10.0", true}, {"v0.45.0", "v0.45.1", true}, {"v0.45.0", "v1.0.0", true},
		{"v1.0.0", "v0.45.0", false}, {"v1.0.0", "v1.0.0", false}, {"dev", "v1.0.0", false}, {"v1.0.0", "dev", false},
		{"v1.0.0-rc1", "v1.0.0", false}, {"v1.0.0", "v1.0.1-dirty", false}, {"v01.0.0", "v2.0.0", false},
	} {
		if got := Older(c.a, c.b); got != c.want {
			t.Errorf("Older(%q, %q) = %v", c.a, c.b, got)
		}
	}
}
