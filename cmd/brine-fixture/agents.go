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
	"github.com/umayr/brine/internal/drafts"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// enableFixtureAgents mounts what agents may do over fixed checks, with drafts
// waiting: two for "homepage", one for "status", and two of new stacks.
func enableFixtureAgents(h *web.Handler, stacks store.StackStore, dir string) error {
	service := &agents.Service{Stacks: stacks, Drafts: drafts.Open(dir), CheckDraft: checkFixtureDraft}
	h.EnableAgents(&agents.Server{Service: service, Settings: agents.SettingsStore{Dir: dir}, Version: func() string { return "fixture" }})
	if _, err := stacks.Create("status", fixturePkl("status")); err != nil {
		return err
	}
	bot := auth.Proposer{TokenID: "fixture", Token: "coding-agent", Proposal: auth.Proposal{New: true}}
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
				"compose.pkl": recipe("homepage", "  services {\n    [\"web\"] {\n      image = \"registry.example.com/synthetic/homepage-with-a-long-name:2.0.0\"\n      ports { \"8080:80\" }\n      volumes { \"/var/run/docker.sock:/var/run/docker.sock:ro\" }\n    }\n  }\n"),
				"links.yaml":  "- Synthetic:\n    href: https://example.test\n",
			}},
		{Stack: "status", Files: map[string]string{"compose.pkl": recipe("status", "  // not valid\n")}},
		{Stack: "notes", New: true, Files: map[string]string{"compose.pkl": recipe("notes", "  services { [\"web\"] { image = \"example/notes:1\" } }\n")}},
		{Stack: "wiki", New: true, Files: map[string]string{"compose.pkl": recipe("wiki", "  services { [\"web\"] { image = \"example/wiki:1\" } }\n")}},
	} {
		if _, err := service.SaveDraft(context.Background(), bot, "", in, ""); err != nil {
			return fmt.Errorf("seed a draft of %s: %w", in.Stack, err)
		}
		time.Sleep(2 * time.Millisecond) // so that their order is certain
	}
	return nil
}

// checkFixtureDraft answers by what the text holds. Nothing is evaluated.
func checkFixtureDraft(_ context.Context, _, _ string, files map[string]string, _ map[string]string) (host.Validation, error) {
	text := files["compose.pkl"]
	if strings.Contains(text, "// not valid") {
		return host.Validation{Reason: host.ReasonEvaluationFailed, Diagnostics: []host.Diagnostic{{File: "compose.pkl", Line: 6, Message: "Cannot find property `servces`."}}}, nil
	}
	out := host.Validation{Valid: true}
	if strings.Contains(text, "docker.sock") {
		out.Needs = []host.Need{
			{Kind: host.NeedEngineSocket, Workload: "web", Value: "/var/run/docker.sock"},
			{Kind: host.NeedImage, Workload: "web", Value: "registry.example.com/synthetic/homepage-with-a-long-name:2.0.0"},
			{Kind: host.NeedPort, Workload: "web", Value: "0.0.0.0:8080/tcp"},
		}
	}
	return out, nil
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
	plan := &agentapi.DeployPlan{Stack: stack, UncheckedSecrets: []string{"homepage-token"}, Changes: []*agentapi.PlannedChange{
		{Resource: &agentapi.DeployResource{Kind: "container", Name: stack + "-web", Service: "web"}, Verb: "recreate", Fields: []*agentapi.PlannedField{
			{Name: "image", Before: "example/web:1", After: "registry.example.com/synthetic/homepage-with-a-long-name:2.0.0"},
			{Name: "env.TOKEN", Redacted: true},
		}},
		{Resource: &agentapi.DeployResource{Kind: "network", Name: stack + "_default"}, Verb: "none"},
	}}
	return stream.SendAndClose(&agentapi.PlanDraftResponse{Answer: &agentapi.PlanDraftResponse_Plan{Plan: plan}})
}
