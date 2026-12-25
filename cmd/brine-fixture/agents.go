package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"google.golang.org/grpc"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agents"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// enableFixtureAgents mounts what agents may do over fixed checks, with drafts
// waiting: two for "homepage", one for "status", and two of new stacks.
func enableFixtureAgents(h *web.Handler, stacks store.StackStore, on *deploys.Service, dir string) error {
	checker := dill.New()
	var err error
	if checker.InProcess, err = fixtureDraftOptions(dir); err != nil {
		return err
	}
	service := &agents.Service{Stacks: stacks, Drafts: drafts.Open(dir), Dill: checker,
		Deploy: func() *hostdeploy.Service { return on.Requests }, Host: on.Host, Variables: on.Variables}
	h.EnableAgents(&agents.Server{Service: service, Settings: agents.SettingsStore{Dir: dir}, Version: func() string { return "fixture" }})
	if _, err := stacks.Create("status", fixturePkl("status")); err != nil {
		return err
	}
	login, err := registrylogin.New("registry.example.com", "synthetic-reader", "fixture-only-not-a-secret", true, nil)
	if err == nil {
		err = registrylogin.Open(dir).Save(login)
	}
	if err != nil {
		return err
	}
	bot := auth.Proposer{TokenID: "fixture", Token: "coding-agent", Maker: auth.LocalOwner, Proposal: auth.Proposal{New: true}}
	for _, name := range []string{"homepage", "status"} {
		st, err := stacks.Get(name)
		if err != nil {
			return err
		}
		bot.Stacks = append(bot.Stacks, auth.BoundStack{Name: name, Made: st.CreatedAt})
	}
	recipe := func(name, services string) string {
		return strings.Replace(fixturePkl(name), "\n}\n", "\n"+services+"}\n", 1)
	}
	for _, in := range []agents.Input{
		{Stack: "homepage", Files: map[string]string{"compose.pkl": recipe("homepage", "  // An earlier try.\n")}},
		{Stack: "homepage", Note: "Moves the page to version 2, which needs the engine's socket to list containers.\nI have not run it.",
			Files: map[string]string{
				"compose.pkl": recipe("homepage", "  local page = \"links\"\n  local links = read(\"\\(page).yaml\").text\n  services {\n    [\"web\"] {\n      image = \"registry.example.com/synthetic/homepage-with-a-long-name:2.0.0\"\n      ports { \"8080:80\" }\n      volumes { \"/var/run/docker.sock:/var/run/docker.sock:ro\" }\n    }\n  }\n"),
				"links.yaml":  "- Synthetic:\n    href: https://example.test\n",
			}},
		{Stack: "status", Files: map[string]string{"compose.pkl": recipe("status", "  // not valid\n  local token = read(\"env:BRINE_VAR_\" + \"TOKEN\")\n")}},
		{Stack: "journal", New: true, Files: map[string]string{"compose.pkl": recipe("journal", "  services { [\"web\"] { image = \"example/journal:1\" } }\n")}},
		{Stack: "wiki", New: true, Files: map[string]string{"compose.pkl": recipe("wiki", "  services { [\"web\"] { image = \"example/wiki:1\" } }\n")}},
	} {
		if _, err := service.SaveDraft(context.Background(), bot, "", in, ""); err != nil {
			return fmt.Errorf("seed a draft of %s: %w", in.Stack, err)
		}
		time.Sleep(2 * time.Millisecond) // so that their order is certain
	}
	return nil
}

// PlanDraft answers a fixed plan. The stack "wiki" is refused.
func (a fixtureAgent) PlanDraft(stream grpc.ClientStreamingServer[agentapi.PlanDraftRequest, agentapi.PlanDraftResponse]) error {
	stack := ""
	for {
		part, err := stream.Recv()
		if err != nil {
			break
		}
		if b := part.GetBegin(); b != nil {
			stack = b.GetStack()
		}
	}
	if stack == "wiki" {
		return stream.SendAndClose(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Refusal{Refusal: &agentapi.Refusal{Reason: string(host.ReasonEvaluationFailed), Detail: "a package that is not on the host"}}})
	}
	if stack == "journal" {
		return stream.SendAndClose(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: &agentapi.DeployPlan{Stack: stack, Changes: []*agentapi.PlannedChange{
			{Resource: &agentapi.DeployResource{Kind: "container", Name: stack + "-web", Service: "web"}, Verb: "create", Fields: []*agentapi.PlannedField{{Name: "image", After: "example/journal:1"}}},
		}}}})
	}
	plan := &agentapi.DeployPlan{Stack: stack, UncheckedSecrets: []string{"homepage-token"}, Changes: []*agentapi.PlannedChange{
		{Resource: &agentapi.DeployResource{Kind: "container", Name: stack + "-web", Service: "web"}, Verb: "recreate", Fields: []*agentapi.PlannedField{
			{Name: "image", Before: "example/web:1", After: "registry.example.com/synthetic/homepage-with-a-long-name:2.0.0"},
			{Name: "env.TOKEN", Redacted: true},
		}},
		{Resource: &agentapi.DeployResource{Kind: "network", Name: stack + "_default"}, Verb: "none"},
	}}
	return stream.SendAndClose(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: plan}})
}
