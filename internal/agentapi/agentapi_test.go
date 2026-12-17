package agentapi

import (
	"fmt"
	"strings"
	"testing"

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
		HostService_PullImage_FullMethodName:            true,
		HostService_RemoveImage_FullMethodName:          true,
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

// No message may gain a field that carries environment values.
func TestNoEnvironmentValues(t *testing.T) {
	messages := File_internal_agentapi_agent_proto.Messages()
	for i := range messages.Len() {
		fields := messages.Get(i).Fields()
		for j := range fields.Len() {
			f := fields.Get(j)
			if strings.Contains(string(f.Name()), "env") && (f.Name() != "environment_names" || f.Kind() != protoreflect.StringKind || f.IsMap()) {
				t.Errorf("%s may carry environment values", f.FullName())
			}
		}
	}
}
