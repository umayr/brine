//go:build integration

package agenthost

// The removal against a real engine. It removes images, so it runs only on a
// disposable engine and only when asked:
//
//	BRINE_TEST_REMOVE_IMAGES=docker go test -tags "$BUILD_TAGS,integration" -run RealRemoval ./internal/agenthost

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

func TestRealRemoval(t *testing.T) {
	t.Parallel()
	cli := os.Getenv("BRINE_TEST_REMOVE_IMAGES")
	if cli == "" {
		t.Skip("set BRINE_TEST_REMOVE_IMAGES to docker or podman, on a disposable engine")
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(cli, args...)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(args, err)
		}
		return strings.TrimSpace(string(out))
	}
	build := func(name string) string {
		t.Helper()
		cmd := exec.Command(cli, "build", "-q", "-t", name, "-")
		// An image of its own, with nothing to pull.
		cmd.Stdin = strings.NewReader("FROM scratch\nLABEL brine.test=" + name + "\nENV N=" + name + "\n")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
		t.Cleanup(func() {
			_ = exec.Command(cli, "rmi", name).Run()
			// The step before the last stays behind on Podman, without a name.
			for _, id := range strings.Fields(run("image", "ls", "-aq", "--filter", "label=brine.test="+name)) {
				_ = exec.Command(cli, "rmi", id).Run()
			}
		})
		// Podman leaves out "sha256:" here and has it in its list.
		return "sha256:" + hexID(run("image", "inspect", "-f", "{{.Id}}", name))
	}
	real, err := engine.NewDockerEngineWithHost(os.Getenv("DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	kind := agentapi.EngineKind_ENGINE_KIND_DOCKER
	if strings.HasSuffix(cli, "podman") {
		kind = agentapi.EngineKind_ENGINE_KIND_PODMAN
	}
	s := &Service{Engine: real, Kind: kind, Access: func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }}
	s.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Snapshots: t.TempDir()})

	const unused, used, mounted = "localhost/brine-test-unused:1", "localhost/brine-test-used:1", "localhost/brine-test-mounted:1"
	ids := map[string]string{unused: build(unused), used: build(used), mounted: build(mounted)}
	// Created, never started: the images have no program.
	containers := []string{
		run("create", "--name", "brine-test-used", used, "/none"),
		run("create", "--name", "brine-test-mounts", "--mount", "type=image,src="+ids[mounted]+",dst=/m", used, "/none"),
	}
	t.Cleanup(func() {
		// Podman removes a container that mounts an image without layers, and
		// still reports an error: what counts is that both are gone.
		_ = exec.Command(cli, append([]string{"rm"}, containers...)...).Run()
		if left := run("ps", "-aq", "--no-trunc", "--filter", "name=brine-test-"); left != "" {
			t.Error("containers left:", left)
		}
	})

	for name, want := range map[string]agentapi.ImageRemoval{
		used:    agentapi.ImageRemoval_IMAGE_REMOVAL_IN_USE,
		mounted: agentapi.ImageRemoval_IMAGE_REMOVAL_IN_USE,
		unused:  agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED,
	} {
		out, err := s.RemoveUnusedImage(t.Context(), &agentapi.RemoveUnusedImageRequest{Id: ids[name], Names: []string{name}, ReviewedAt: timestamppb.New(time.Now())})
		if err != nil || out.GetOutcome() != want {
			t.Error(name, out, err)
		}
	}
	left := strings.Fields(run("image", "ls", "-q", "--no-trunc"))
	if slices.Contains(left, ids[unused]) || !slices.Contains(left, ids[used]) || !slices.Contains(left, ids[mounted]) {
		t.Fatalf("want %v without %s, have %v", ids, unused, left)
	}
	t.Log("nameless steps of the removed image that stay:", len(strings.Fields(run("image", "ls", "-aq", "--filter", "label=brine.test="+unused))))
}
