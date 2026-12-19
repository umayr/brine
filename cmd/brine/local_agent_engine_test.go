package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
)

// ownHost reaches Brine's own agent under one ID, as B5c will.
type ownHost struct{ agent *localAgent }

func (h ownHost) Client(id string) (agentapi.HostServiceClient, error) {
	if id != "local" {
		return nil, fmt.Errorf("no host %q", id)
	}
	return h.agent.Client(), nil
}

// TestBrinesOwnAgentPlansOnARealEngine starts Brine's own agent the way Brine
// does and has it upload and plan a synthetic stack. Nothing is applied, so the
// engine is not changed.
//
// Set BRINE_DEPLOY_TEST_HOST to a throwaway engine's local socket
// (unix:///path) and BRINE_DEPLOY_TEST_KIND to docker or podman, and have pkl
// on the path.
func TestBrinesOwnAgentPlansOnARealEngine(t *testing.T) {
	address, kind := os.Getenv("BRINE_DEPLOY_TEST_HOST"), os.Getenv("BRINE_DEPLOY_TEST_KIND")
	if !strings.HasPrefix(address, "unix://") {
		t.Skip("set BRINE_DEPLOY_TEST_HOST to a throwaway engine's unix:// socket")
	}
	if kind != "podman" {
		kind = "docker"
	}
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl is not installed")
	}
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", dillModule).Output()
	if err != nil {
		t.Fatal(err)
	}
	schema, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(out)), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	containers, err := engine.NewDockerEngineWithHost(address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { containers.Close() })
	// Unix socket paths are short; the default temporary folder may not be.
	data, err := os.MkdirTemp("", "b5a")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	workspace := filepath.Join(data, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	own, err := startLocalAgent(data, filepath.Join(data, "secrets"), kind, address, true, func(string) (string, error) { return workspace, nil }, containers, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(own.Close)
	d := waitForDeploy(t, own.Client())
	if d.GetEngine().GetId() == "" || !strings.HasPrefix(d.GetEngine().GetId(), kind+":") {
		t.Fatalf("engine %v", d.GetEngine())
	}

	stack := fmt.Sprintf("b5a-%d", time.Now().UnixNano()%1_000_000)
	main := fmt.Sprintf("amends \"dill.pkl\"\nconfig {\n  engine = %q\n  services {\n    [\"web\"] {\n      image = \"docker.io/library/alpine:3.22\"\n      command = List(\"sleep\", \"3600\")\n    }\n  }\n}\n", kind)
	files := map[string]string{"dill.pkl": string(schema), "main.pkl": main}
	svc := hostdeploy.New(ownHost{own}, hostdeploy.NewStore(t.TempDir()), nil)
	rec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: stack, Host: "local", Actor: "owner", Entrypoint: "main.pkl",
		Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
		}}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := hostdeploy.PlanOf(rec)
	if err != nil || rec.TakeOver || rec.EngineID != d.GetEngine().GetId() {
		t.Fatalf("record %+v: %v", rec, err)
	}
	created := false
	for _, ch := range plan.GetChanges() {
		created = created || ch.GetVerb() == "create"
	}
	if !created {
		t.Fatalf("plan creates nothing: %v", plan)
	}
	if list, err := containers.ListContainers(t.Context()); err == nil {
		for _, c := range list {
			if strings.Contains(c.Name, stack) {
				t.Fatalf("planning made container %s", c.Name)
			}
		}
	}
}
