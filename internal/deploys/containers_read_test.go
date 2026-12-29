package deploys

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// listHost is a host that answers only the list of its containers.
type listHost struct {
	agentapi.HostServiceClient
	list func(context.Context) (*agentapi.ListContainersResponse, error)
}

func (h listHost) ListContainers(ctx context.Context, _ *agentapi.ListContainersRequest, _ ...grpc.CallOption) (*agentapi.ListContainersResponse, error) {
	return h.list(ctx)
}

func reading(list func(context.Context) (*agentapi.ListContainersResponse, error)) *Service {
	dir := &Hosts{Local: listHost{list: list}}
	return &Service{Requests: &hostdeploy.Service{Deps: hostdeploy.Deps{Dir: dir}}}
}

// Every field a host reports of a container arrives. A new one fails here until
// it is translated.
func TestContainersKeepEveryField(t *testing.T) {
	t.Parallel()
	read := func(sent *agentapi.Container) engine.ContainerInfo {
		t.Helper()
		s := reading(func(context.Context) (*agentapi.ListContainersResponse, error) {
			return &agentapi.ListContainersResponse{Containers: []*agentapi.Container{sent}}, nil
		})
		by, err := s.Containers(t.Context(), hostdeploy.LocalHost)
		if err != nil || len(by[sent.Stack]) != 1 {
			t.Fatalf("read %v, %v", by, err)
		}
		return by[sent.Stack][0]
	}
	bare := reflect.ValueOf(read(&agentapi.Container{Stack: "web"}))
	fields := (&agentapi.Container{}).ProtoReflect().Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		name := string(field.Name())
		want := strings.ReplaceAll(name, "_", "")
		if name == "created_at" {
			want = "created"
		}
		sent := &agentapi.Container{Stack: "web"}
		m := sent.ProtoReflect()
		switch {
		case field.IsMap():
			m.Mutable(field).Map().Set(protoreflect.ValueOfString("k").MapKey(), protoreflect.ValueOfString("v"))
		case field.IsList() && field.Kind() == protoreflect.StringKind:
			m.Mutable(field).List().Append(protoreflect.ValueOfString("v"))
		case field.Kind() == protoreflect.StringKind:
			m.Set(field, protoreflect.ValueOfString("v"))
		case field.Kind() == protoreflect.BoolKind:
			m.Set(field, protoreflect.ValueOfBool(true))
		case field.Kind() == protoreflect.Int64Kind:
			m.Set(field, protoreflect.ValueOfInt64(7))
		case field.Kind() == protoreflect.Uint64Kind:
			m.Set(field, protoreflect.ValueOfUint64(7))
		case field.Message() != nil && field.Message().FullName() == "google.protobuf.Timestamp":
			m.Set(field, protoreflect.ValueOfMessage(timestamppb.New(time.Unix(7, 0)).ProtoReflect()))
		default:
			t.Fatalf("%s: give this test a value of its kind", name)
		}
		got := reflect.ValueOf(read(sent))
		same := func(f string) bool { return strings.EqualFold(f, want) }
		after := got.FieldByNameFunc(same)
		if !after.IsValid() {
			t.Errorf("%s: engine.ContainerInfo has no field by this name; translate it and name it here", name)
		} else if reflect.DeepEqual(bare.FieldByNameFunc(same).Interface(), after.Interface()) {
			t.Errorf("%s is not translated", name)
		}
	}
}

func TestContainersAreByStack(t *testing.T) {
	t.Parallel()
	s := reading(func(context.Context) (*agentapi.ListContainersResponse, error) {
		return &agentapi.ListContainersResponse{Containers: []*agentapi.Container{
			{Id: "1", Stack: "web"}, {Id: "2"}, {Id: "3", Stack: "db"}, {Id: "4", Stack: "web"},
		}}, nil
	})
	by, err := s.Containers(t.Context(), hostdeploy.LocalHost)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for stack, list := range by {
		for _, c := range list {
			ids[stack] += c.ID
		}
	}
	if want := map[string]string{"web": "14", "db": "3"}; !reflect.DeepEqual(ids, want) {
		t.Errorf("by stack %v, want %v", ids, want)
	}
}

func TestContainersGiveAHostEightSeconds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := reading(func(ctx context.Context) (*agentapi.ListContainersResponse, error) {
			<-ctx.Done()
			return nil, status.FromContextError(ctx.Err()).Err()
		})
		from := time.Now()
		by, err := s.Containers(t.Context(), hostdeploy.LocalHost)
		if took := time.Since(from); took != 8*time.Second {
			t.Errorf("gave up after %v", took)
		}
		if by != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("read %v, %v", by, err)
		}
	})
}

// A host that is not reached has not said that it has no containers.
func TestContainersOfAnUnreachedHostAreAnError(t *testing.T) {
	t.Parallel()
	s := reading(func(context.Context) (*agentapi.ListContainersResponse, error) {
		return nil, status.Error(codes.Unavailable, "gone")
	})
	for _, host := range []string{hostdeploy.LocalHost, "not-connected"} {
		if by, err := s.Containers(t.Context(), host); err == nil || by != nil {
			t.Errorf("%s: read %v, %v", host, by, err)
		}
	}
}
