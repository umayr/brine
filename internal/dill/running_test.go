package dill

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/internal/agentapi"
)

type olderAgent struct{ agentapi.HostServiceClient }

func (olderAgent) Client(string) (agentapi.HostServiceClient, error) { return olderAgent{}, nil }

func (olderAgent) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}}, nil
}

// An older agent is never asked for what it cannot answer.
func TestFromHostSaysWhenTheAgentIsTooOld(t *testing.T) {
	_, err := FromHost(context.Background(), olderAgent{}, "h1", App{Project: "app", Name: "app"})
	if err == nil || !strings.Contains(err.Error(), "too old") {
		t.Fatal(err)
	}
}

func TestASettingTheConverterCannotTakeIsSaidAndLeftOut(t *testing.T) {
	compose := "services:\n  web:\n    image: web\n    ports: [\"80:80\", \"80:80\"]\n    labels:\n      dill.stack: other\n"
	out, err := convertDescription(&agentapi.DescribeProjectResponse{Compose: compose,
		Environment: map[string]*agentapi.ServiceEnvironment{"web": {Values: map[string]string{"A": "hidden"}}}}, "app", "docker")
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Blockers) == 0 || out.Result.Values["A"] != "hidden" || strings.Contains(strings.Join(out.Blockers, " ")+string(out.Result.Pkl), "hidden") {
		t.Fatal(out.Blockers, string(out.Result.Pkl))
	}
}
