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

// partless is an agent from before several apps, or a part of one, could be read.
type partless struct{ olderAgent }

func (partless) Client(string) (agentapi.HostServiceClient, error) { return partless{}, nil }

func (partless) Describe(context.Context, *agentapi.DescribeRequest, ...grpc.CallOption) (*agentapi.DescribeResponse, error) {
	return &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER},
		Features: []agentapi.Feature{agentapi.Feature_FEATURE_DESCRIBE_PROJECT}}, nil
}

func (partless) DescribeProject(context.Context, *agentapi.DescribeProjectRequest, ...grpc.CallOption) (*agentapi.DescribeProjectResponse, error) {
	return &agentapi.DescribeProjectResponse{Compose: "services:\n  web:\n    image: web\n"}, nil
}

func TestAnAgentWithoutPartsStillBringsInAWholeApp(t *testing.T) {
	whole := App{Project: "app", Name: "app"}
	if out, err := FromHost(t.Context(), partless{}, "h1", whole); err != nil || len(out.Result.Pkl) == 0 || len(out.Services) != 0 {
		t.Fatal(out, err)
	}
	if _, err := FromHost(t.Context(), partless{}, "h1", App{Project: "app", Name: "app", Services: []string{"web"}}); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Error(err)
	}
	if _, err := SeveralFromHost(t.Context(), partless{}, "h1", []App{whole}); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Error(err)
	}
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
