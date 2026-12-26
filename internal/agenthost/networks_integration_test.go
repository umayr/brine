//go:build integration

package agenthost

// Making and removing networks on a real engine. It runs only when asked, on a
// disposable engine with debian:trixie-slim, DOCKER_HOST naming the engine that
// both it and the docker command then use:
//
//	BRINE_TEST_NETWORKS=docker go test -tags "$BUILD_TAGS,integration" -run RealNetworks ./internal/agenthost

import (
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

func TestRealNetworks(t *testing.T) {
	t.Parallel()
	kindName := os.Getenv("BRINE_TEST_NETWORKS")
	if kindName == "" {
		t.Skip("set BRINE_TEST_NETWORKS to docker or podman, on a disposable engine")
	}
	const image = "docker.io/library/debian:trixie-slim"
	docker := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatal(args, err, string(out))
		}
		return strings.TrimSpace(string(out))
	}
	real, err := engine.NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	kind := agentapi.EngineKind_ENGINE_KIND_DOCKER
	if kindName == "podman" {
		kind = agentapi.EngineKind_ENGINE_KIND_PODMAN
	}
	s := &Service{Engine: real, Kind: kind, Access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }, Logf: t.Logf}
	s.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Snapshots: t.TempDir()})

	names := []string{"brine-test-net-plain", "brine-test-net-range", "brine-test-net-six", "brine-test-net-inner", "brine-test-net-set", "brine-test-net-owned"}
	containers := []string{"brine-test-self", "brine-test-a", "brine-test-made"}
	t.Cleanup(func() {
		for _, c := range containers {
			_ = exec.Command("docker", "rm", "-f", c).Run()
		}
		for _, n := range names {
			_ = exec.Command("docker", "network", "rm", n).Run()
		}
	})

	// A container on the engine's default network reads the host's routes.
	self := docker("run", "-d", "--name", "brine-test-self", image, "sleep", "600")
	direct, err := real.HostRoutes(t.Context(), "")
	if err != nil || len(direct) == 0 {
		t.Fatal(direct, err)
	}
	through, err := real.HostRoutes(t.Context(), self)
	t.Logf("routes: %v; through a container: %v", direct, through)
	// Rootless engines keep their own routes to themselves, so both are of the
	// host's namespace either way.
	if err != nil || !reflect.DeepEqual(direct, through) {
		t.Errorf("through a container: %v, %v; on the host: %v", through, err, direct)
	}
	if left := docker("ps", "-aq", "--filter", "ancestor="+image, "--filter", "status=exited"); left != "" {
		t.Error("the helper stayed:", left)
	}

	find := func(name string) engine.NetworkResource {
		t.Helper()
		inv := real.ReadResourceInventory(t.Context())
		s.markOwnNetworks(t.Context(), inv.Networks)
		i := slices.IndexFunc(inv.Networks, func(n engine.NetworkResource) bool { return n.Name == name })
		if i < 0 || !inv.AttachmentsComplete {
			t.Fatalf("%s not found or attachments unknown: %+v", name, inv)
		}
		return inv.Networks[i]
	}
	create := func(request *agentapi.CreateNetworkRequest) *agentapi.CreateNetworkResponse {
		t.Helper()
		answer, err := s.CreateNetwork(t.Context(), request)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	for _, request := range []*agentapi.CreateNetworkRequest{
		{Name: "brine-test-net-plain"},
		{Name: "brine-test-net-range", Range: "10.213.0.0/16"},
		{Name: "brine-test-net-six", Ipv6: true},
		{Name: "brine-test-net-inner", Internal: true, Ipv6: true},
		{Name: "brine-test-net-set", Subnet: "10.214.5.0/24", Gateway: "10.214.5.254", Ipv6: true},
	} {
		if out := create(request); out.GetOutcome() != agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE {
			t.Errorf("%s: %v", request.Name, out)
			continue
		}
		n := find(request.Name)
		t.Logf("%s: %v", n.Name, n.Subnets)
		if !n.MadeByBrine || n.Fixed != "" || len(n.Subnets) == 0 {
			t.Errorf("made %+v", n)
		}
		six := slices.ContainsFunc(n.Subnets, func(s string) bool { return strings.Contains(s, ":") })
		if six != request.Ipv6 {
			t.Errorf("%s: IPv6 %v, subnets %v", n.Name, request.Ipv6, n.Subnets)
		}
		// Names resolve on it, as stacks sharing it need.
		docker("run", "-d", "--name", "brine-test-a", "--network", n.Name, image, "sleep", "600")
		docker("run", "--rm", "--network", n.Name, image, "getent", "hosts", "brine-test-a")
		docker("rm", "-f", "brine-test-a")
	}
	if n := find("brine-test-net-range"); !slices.Contains(n.Subnets, "10.213.0.0/24") {
		t.Error("not from the range:", n.Subnets)
	}
	for _, subnet := range []string{"10.214.0.0/16", direct[0].Prefix.String()} {
		if out := create(&agentapi.CreateNetworkRequest{Name: "brine-test-net-owned", Subnet: subnet}); !strings.Contains(out.GetReason(), "overlaps") {
			t.Errorf("%s: %v", subnet, out)
		}
	}

	remove := func(name string) *agentapi.RemoveNetworkResponse {
		t.Helper()
		out, err := s.RemoveNetwork(t.Context(), &agentapi.RemoveNetworkRequest{Id: find(name).ID, Name: name, Confirm: name})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// Attached: created and never started, then stopped.
	docker("create", "--name", "brine-test-made", "--network", "brine-test-net-plain", image, "true")
	for _, state := range []string{"created", "stopped"} {
		if out := remove("brine-test-net-plain"); !strings.Contains(out.GetReason(), "brine-test-made") {
			t.Errorf("%s: %v", state, out)
		}
		docker("start", "-a", "brine-test-made")
	}
	docker("rm", "brine-test-made")
	docker("network", "create", "--label", "dill.managed=true", "--label", "dill.stack=app", "brine-test-net-owned")
	if out := remove("brine-test-net-owned"); out.GetReason() != "owned by stack app" {
		t.Error(out)
	}
	// Podman's API calls its default network bridge too.
	if out := remove("bridge"); out.GetReason() != "the engine's own" {
		t.Error(out)
	}
	for _, name := range names[:5] {
		if out := remove(name); out.GetOutcome() != agentapi.NetworkOutcome_NETWORK_OUTCOME_DONE {
			t.Errorf("%s: %v", name, out)
		}
	}
}
