package agentlink

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
)

// A panic ends its call only. The log says where it was and leaves out its
// value, which can hold configuration.
func TestAPanicIsLoggedWithoutItsValue(t *testing.T) {
	var logged string
	g := guard{
		access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY },
		logf:   func(format string, args ...any) { logged = fmt.Sprintf(format, args...) },
	}
	method := agentapi.HostService_ListContainers_FullMethodName
	_, err := g.unary(t.Context(), nil, &grpc.UnaryServerInfo{FullMethod: method}, func(context.Context, any) (any, error) {
		panic("planted value")
	})
	if agentapi.ReasonOf(err) != agentapi.ReasonInternal || strings.Contains(err.Error(), "planted") {
		t.Fatal(err)
	}
	if !strings.Contains(logged, method) || !strings.Contains(logged, "guard_test.go:") || strings.Contains(logged, "planted") {
		t.Fatal("log:", logged)
	}
}
