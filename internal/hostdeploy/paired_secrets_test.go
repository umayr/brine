package hostdeploy_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
	"github.com/docker/docker/pkg/stdcopy"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/secretproviders"
	"github.com/umayr/brine/internal/secrets"
	"github.com/umayr/brine/internal/store"
)

// pairedProvider hands out one synthetic value, as a provider connection would.
// The value can be rotated.
type pairedProvider struct{ value *atomic.Value }

func newPairedProvider(value string) pairedProvider {
	p := pairedProvider{new(atomic.Value)}
	p.value.Store(value)
	return p
}

func (p pairedProvider) Acquire(context.Context, secrets.Selector) (secrets.Value, error) {
	return secrets.NewValue([]byte(p.value.Load().(string)))
}
func (pairedProvider) ManagedConnections() []secretproviders.Connection {
	return []secretproviders.Connection{{ID: "vault", Kind: "Vault KV v2"}}
}

func containerLogs(t *testing.T, address, stack string) string {
	t.Helper()
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	list, err := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stack))})
	if err != nil || len(list) != 1 {
		t.Fatalf("containers of %s: %d %v", stack, len(list), err)
	}
	logs, err := docker.ContainerLogs(t.Context(), list[0].ID, container.LogsOptions{ShowStdout: true, ShowStderr: true})
	if err != nil {
		t.Fatal(err)
	}
	defer logs.Close()
	var out, errs bytes.Buffer
	if _, err := stdcopy.StdCopy(&out, &errs, logs); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return out.String() + errs.String()
}

func containerCount(t *testing.T, address, stack string) int {
	t.Helper()
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatal(err)
	}
	defer docker.Close()
	list, err := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stack))})
	if err != nil {
		t.Fatal(err)
	}
	return len(list)
}

// TestPairedSecretFiles deploys a stack with a managed secret binding through a
// real agent: Brine writes the file before the request, the container reads the
// exact bytes, a file with the wrong owner that Brine did not write is refused,
// and a write while the stack's request is running is answered stack_busy.
//
// It must run where the engine's filesystem is the test's (inside the engine's
// own machine, such as a Docker-in-Docker container), because the secret files
// are bind-mounted from the agent's folder. Set the same variables as
// TestPairedHostFlow, and BRINE_DEPLOY_TEST_SECRETS=1.
func TestPairedSecretFiles(t *testing.T) {
	if os.Getenv("BRINE_DEPLOY_TEST_SECRETS") == "" {
		t.Skip("set BRINE_DEPLOY_TEST_SECRETS=1 on the engine's own machine")
	}
	rig := startPaired(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	stack, busy := "b4b-sec-"+suffix, "b4b-busy-"+suffix
	t.Cleanup(func() { removeStacks(t, rig.address, stack, busy) })
	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	const value = "synthetic/value=with+odd chars\x01\x02 and no newline"

	dataDir := t.TempDir()
	stacks, err := store.NewFSStore(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{stack, busy} {
		if _, err := stacks.Create(name, "value = 1\n"); err != nil {
			t.Fatal(err)
		}
	}
	records := secretfiles.NewStore(dataDir, stacks)
	if err := records.Set(stack, "db-password", 0, "owner", &secretfiles.Binding{Connection: "vault", Kind: secrets.KindVault, Path: "kv/app", Key: "password"}); err != nil {
		t.Fatal(err)
	}
	manager := secretfiles.NewManager(records)
	provider := newPairedProvider(value)
	manager.Providers = provider
	svc := hostdeploy.New(rig.manager, hostdeploy.NewStore(t.TempDir()), manager)

	main := fmt.Sprintf(`amends "dill.pkl"
config {
  engine = %q
  name = %q
  secrets { new { name = "db-password" } }
  services {
    ["web"] {
      image = "docker.io/library/alpine:3.22"
      command = List("sh", "-c", "cat /run/secrets/db-password; echo; sleep 3600")
      secrets { new { name = "db-password"; target = "/run/secrets/db-password" } }
    }
  }
}
`, rig.kindName, stack)
	source := hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
		files := map[string]string{"dill.pkl": string(schema), "main.pkl": main}
		return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
	}}
	in := hostdeploy.PlanInput{Stack: stack, Host: rig.hostID, Actor: "owner", Entrypoint: "main.pkl", Source: source}
	apply := func(rec *hostdeploy.Record) (hostdeploy.Progress, error) {
		run, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: rec.Stack, RequestID: rec.RequestID, Host: rig.hostID, Actor: "owner"})
		if err != nil {
			return hostdeploy.Progress{}, err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		for from := 0; ; {
			p := run.Wait(ctx, from)
			if p.Done {
				return p, nil
			}
			if ctx.Err() != nil {
				t.Fatal("the run did not finish")
			}
			from = p.Next
		}
	}

	// A file at the path that Brine did not write, owned by someone else. Dill
	// reads the files while it plans, so the refusal comes with the review.
	folder := filepath.Join(rig.secrets, stack)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(folder, "db-password")
	if err := os.WriteFile(foreign, []byte("not brine's"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(foreign, 1234, 1234); err != nil {
		t.Skipf("cannot make a file with another owner: %v", err)
	}
	_, err = svc.Plan(t.Context(), in)
	t.Logf("plan with a foreign file: %v", err)
	if err == nil || !strings.Contains(err.Error(), "db-password") {
		t.Fatalf("a file with the wrong owner was not refused by name: %v", err)
	}
	if n := containerCount(t, rig.address, stack); n != 0 {
		t.Fatalf("%d containers exist after the refusal", n)
	}
	if got, _ := os.ReadFile(foreign); string(got) != "not brine's" {
		t.Fatal("the foreign file was overwritten")
	}
	if blocked, _ := svc.Store.Unresolved(stack); blocked != nil {
		t.Fatalf("a refusal before sending left the stack blocked: %+v", blocked)
	}
	if err := os.Remove(foreign); err != nil {
		t.Fatal(err)
	}

	// Brine writes the file, then applies; the container reads the exact bytes.
	rec, err := svc.Plan(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(filepath.Join(folder, "db-password")); err != nil || st.Mode().Perm() != 0o400 {
		t.Fatalf("the plan did not leave the file for Dill to read: %v %v", st, err)
	}
	p, err := apply(rec)
	if err != nil || p.Result.GetOutcome() != "succeeded" {
		t.Fatalf("apply: %+v %v", p, err)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(300 * time.Millisecond) {
		if containerLogs(t, rig.address, stack) == value+"\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the container read %q (%s)", containerLogs(t, rig.address, stack), containerState(t, rig.address, stack))
		}
	}
	st, err := os.Stat(filepath.Join(folder, "db-password"))
	if err != nil || st.Mode().Perm() != 0o400 {
		t.Fatalf("file on the host: %v %v", st, err)
	}
	applied, err := records.Applied(stack, secretfiles.RemoteTarget(rig.hostID))
	if err != nil || len(applied) != 1 || applied[0].Name != "db-password" {
		t.Fatalf("requirements were not promoted: %v %v", applied, err)
	}

	// Rotation: the same value changes nothing in the review, and a rotated one
	// shows the service that reads it as changed, before anything is applied.
	changedContainers := func(rec *hostdeploy.Record) []string {
		var plan agentapi.DeployPlan
		if err := protojson.Unmarshal(rec.Plan, &plan); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range plan.GetChanges() {
			if c.GetResource().GetKind() == "container" && c.GetVerb() != "" && c.GetVerb() != "none" && c.GetVerb() != "unchanged" {
				out = append(out, c.GetVerb()+" "+c.GetResource().GetName())
			}
		}
		return out
	}
	same, err := svc.Plan(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := changedContainers(same); len(got) != 0 {
		t.Fatalf("an unchanged secret planned changes: %v", got)
	}
	provider.value.Store(value + " rotated")
	rotated, err := svc.Plan(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := changedContainers(rotated); len(got) == 0 {
		t.Fatalf("a rotated secret planned no change to the service that reads it: %s", rotated.Plan)
	} else {
		t.Logf("rotation plans: %v", got)
	}
	provider.value.Store(value)

	// A write while a request on the stack runs is refused as busy by Dill.
	waitMain := strings.Replace(main, `secrets { new { name = "db-password" } }`, "", 1)
	waitMain = strings.Replace(waitMain, `secrets { new { name = "db-password"; target = "/run/secrets/db-password" } }`, "healthcheck {\n        test = new ExecTest { argv { \"false\" } }\n        interval = 1.s\n        retries = 1000\n      }", 1)
	waitRec, err := svc.Plan(t.Context(), hostdeploy.PlanInput{Stack: busy, Host: rig.hostID, Actor: "owner", Entrypoint: "main.pkl", Source: hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
		files := map[string]string{"dill.pkl": string(schema), "main.pkl": waitMain}
		return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
	}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Apply(t.Context(), hostdeploy.ApplyInput{Stack: busy, RequestID: waitRec.RequestID, Host: rig.hostID, Actor: "owner"}); err != nil {
		t.Fatal(err)
	}
	c, err := rig.manager.Client(rig.hostID)
	if err != nil {
		t.Fatal(err)
	}
	var reason string
	for deadline := time.Now().Add(time.Minute); time.Now().Before(deadline); time.Sleep(300 * time.Millisecond) {
		resp, err := c.WriteSecret(t.Context(), &agentapi.WriteSecretRequest{Stack: busy, Grant: &agentapi.SecretGrant{Name: "late", Mode: 0o400}, Value: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		if reason = resp.GetRefusal().GetReason(); reason == "stack_busy" {
			break
		}
	}
	if reason != "stack_busy" {
		t.Fatalf("a write during an apply answered %q", reason)
	}
	if _, err := svc.Cancel(t.Context(), busy, waitRec.RequestID); err != nil {
		t.Fatal(err)
	}
}

func containerState(t *testing.T, address, stack string) string {
	t.Helper()
	docker, err := client.NewClientWithOpts(client.WithHost(address), client.WithAPIVersionNegotiation())
	if err != nil {
		return err.Error()
	}
	defer docker.Close()
	list, _ := docker.ContainerList(t.Context(), container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stack))})
	if len(list) != 1 {
		return fmt.Sprintf("%d containers", len(list))
	}
	return fmt.Sprintf("%s %s mounts=%v", list[0].State, list[0].Status, list[0].Mounts)
}
