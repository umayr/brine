package agenthost

import (
	"context"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

type ownMounts struct {
	Engine
	mounts []engine.MountAttachment
}

func (o ownMounts) InspectContainer(context.Context, string) (*engine.ContainerInfo, error) {
	return &engine.ContainerInfo{Mounts: o.mounts}, nil
}

// A review that would mount from a data folder the engine has elsewhere fails
// a check; one that cannot tell does not.
func TestUnseenDataFolder(t *testing.T) {
	t.Parallel()
	mount := func(source, destination string) engine.MountAttachment {
		return engine.MountAttachment{Source: source, Destination: destination}
	}
	for _, c := range []struct {
		name, dir string
		mounts    []engine.MountAttachment
		refused   bool
	}{
		{"same path", "/var/lib/brine", []engine.MountAttachment{mount("/var/lib/brine", "/var/lib/brine")}, false},
		{"parent at the same path", "/srv/brine/data", []engine.MountAttachment{mount("/srv", "/srv")}, false},
		{"Docker Desktop", "/Users/a/brine", []engine.MountAttachment{mount("/host_mnt/Users/a/brine", "/Users/a/brine")}, false},
		{"volume", "/data", []engine.MountAttachment{mount("/var/lib/docker/volumes/brine-data/_data", "/data")}, true},
		{"other folder", "/var/lib/brine", []engine.MountAttachment{mount("/opt/brine", "/var/lib/brine")}, true},
		{"not mounted", "/var/lib/brine", []engine.MountAttachment{mount("/run/x.sock", "/run/x.sock")}, true},
		{"mounts not reported", "/data", nil, false},
		{"source not reported", "/data", []engine.MountAttachment{mount("", "/data")}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := &Service{OwnDataFolder: true, Self: "me", Engine: ownMounts{mounts: c.mounts}}
			root := c.dir + "/local-agent/stacks/web"
			plan := &host.Plan{Checks: []host.Check{{ID: host.CheckBindSource, Status: host.CheckPass, Resource: host.Resource{Kind: host.Bind, Name: root + "/html"}}}}
			if got := s.refuseUnseen(context.Background(), root, plan); got != c.refused {
				t.Fatalf("refused = %v, want %v", got, c.refused)
			}
			want := host.CheckPass
			if c.refused {
				want = host.CheckFail
			}
			if len(plan.Checks) != 1 || plan.Checks[0].Status != want {
				t.Fatalf("checks = %+v", plan.Checks)
			}
			// A plan that mounts nothing from there is left alone.
			if s.refuseUnseen(context.Background(), root, &host.Plan{}) {
				t.Fatal("refused a plan that uses nothing of the folder")
			}
		})
	}
}

// An automatic deploy applies without a review, so Apply refuses too, before
// Dill's Apply is called.
func TestApplyRefusesUnseenDataFolder(t *testing.T) {
	t.Parallel()
	client, fake, service, dir := deploying(t)
	service.OwnDataFolder, service.Self = true, "me"
	service.Engine = ownMounts{mounts: []engine.MountAttachment{{Source: "/var/lib/docker/volumes/brine-data/_data", Destination: "/data"}}}
	service.EnableDeploy(&Deploying{Deployer: fake, Snapshots: dir, BindRoot: func(string) (string, error) { return "/data/local-agent/stacks/web", nil }})
	fake.changes = []host.Change{{Resource: host.Resource{Kind: host.File, Name: "greeting.txt"}, Verb: host.VerbCreate}}
	uploaded, err := uploadSummed(t, client, "web", archive(t, [2]string{"compose.pkl", "x"}))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.Apply(context.Background(), &agentapi.ApplyRequest{RequestId: "0123456789abcdef0123456789abcdef", Digest: "digest-1",
		Request: &agentapi.DeployRequest{Action: agentapi.DeployAction_DEPLOY_ACTION_UP, Stack: "web", Recipe: &agentapi.DeployRecipe{SnapshotId: uploaded.GetSnapshotId(), Entrypoint: "compose.pkl"}}})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := stream.Recv()
	if err != nil || answer.GetRefusal().GetReason() != string(host.ReasonCheckFailed) || !strings.Contains(answer.GetRefusal().GetDetail(), "README") {
		t.Fatalf("answer = %v, %v", answer, err)
	}
	select {
	case <-fake.started:
		t.Fatal("Dill's Apply ran")
	default:
	}
}
