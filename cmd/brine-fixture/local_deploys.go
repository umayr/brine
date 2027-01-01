package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/registrylogin"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// localDeployGitStack is the Git stack the local-deploys fixture adds, so that
// the page's Git push control can be exercised.
const localDeployGitStack = "repo"

// localAutoDeployStack is a Git stack with auto-deploy on, whose last pass was
// refused. Nothing polls here: the status is noted once.
const localAutoDeployStack = "auto"

// fixtureAgent is the synthetic agent: it lists the fixture engine's containers as the real agent does, describes itself as able to deploy,
// takes an upload, and answers a plan, the secret requirements and their status
// with fixed values. Only the rollback fixture answers Apply, with a fixed
// result: nothing is ever run on an engine.
type fixtureAgent struct {
	*agenthost.Service
	access   func() agentapi.Access
	rollback bool // also reports recover, and rollback with it
	down     bool // cannot reach its engine
	// written are the secret files "written" since the start, by stack and name.
	// Nothing is stored: the values are dropped.
	written *sync.Map
	// lacks says of which stacks a secret is still to be set.
	lacks func(stack string) bool
	// held are the runs of --synthetic-jobs that hold requests up.
	held *heldRuns
}

// WriteSecret answers success, a refusal for the value "refused" and a failure
// with no outcome for "unknown".
func (a fixtureAgent) WriteSecret(_ context.Context, r *agentapi.WriteSecretRequest) (*agentapi.WriteSecretResponse, error) {
	switch string(r.GetValue()) {
	case "refused":
		return &agentapi.WriteSecretResponse{Refusal: &agentapi.Refusal{Reason: "secret_file_external"}}, nil
	case "unknown":
		return nil, errors.New("no answer")
	}
	a.written.Store(r.GetStack()+"/"+r.GetGrant().GetName(), true)
	return &agentapi.WriteSecretResponse{}, nil
}

func (a fixtureAgent) Describe(context.Context, *agentapi.DescribeRequest) (*agentapi.DescribeResponse, error) {
	info := &agentapi.EngineInfo{Id: "docker:fixture", Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}
	if a.down {
		info = nil
	}
	return &agentapi.DescribeResponse{
		Engine: info,
		Deploy: &agentapi.DeployInfo{SecretFiles: true},
		Access: a.access(),
	}, nil
}

// GetDiskUsage answers two unused images, one of them kept, and no build cache.
func (fixtureAgent) GetDiskUsage(context.Context, *agentapi.GetDiskUsageRequest) (*agentapi.GetDiskUsageResponse, error) {
	amount := func(count, size uint64) *agentapi.Amount { return &agentapi.Amount{Count: &count, Bytes: &size} }
	image := func(c, name, kept string) *agentapi.DiskImage {
		return &agentapi.DiskImage{Id: "sha256:" + hexRun(c, 64), Names: []string{name}, SizeBytes: 120000000, Kept: kept}
	}
	return &agentapi.GetDiskUsageResponse{
		ObservedAt: timestamppb.Now(), EngineId: "docker:fixture",
		Images: amount(5, 1220000000), StoppedContainers: amount(0, 0), Volumes: amount(2, 3<<30), UnusedImages: amount(2, 240000000),
		DiskImages: []*agentapi.DiskImage{image("e", "registry.example/left:1", ""), image("f", "registry.example/data:1", "snapshot")},
	}, nil
}

// RemoveUnusedImage removes nothing and says it did.
func (fixtureAgent) RemoveUnusedImage(context.Context, *agentapi.RemoveUnusedImageRequest) (*agentapi.RemoveUnusedImageResponse, error) {
	return &agentapi.RemoveUnusedImageResponse{Outcome: agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED}, nil
}

func (fixtureAgent) UploadProject(stream grpc.ClientStreamingServer[agentapi.UploadProjectRequest, agentapi.UploadProjectResponse]) error {
	var size uint64
	for {
		part, err := stream.Recv()
		if err != nil {
			break
		}
		size += uint64(len(part.GetChunk()))
	}
	return stream.SendAndClose(&agentapi.UploadProjectResponse{SnapshotId: hexRun("5", 32), Digest: hexRun("d", 64), FileCount: 1, SizeBytes: size})
}

func (a fixtureAgent) Plan(_ context.Context, r *agentapi.PlanRequest) (*agentapi.PlanResponse, error) {
	req := r.GetRequest()
	if e, ok := a.Engine.(agentEngine); ok && e.networks != nil && !e.networks.has(missingNetworkName) {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "engine_error", Checks: []*agentapi.PlanCheck{
			{Id: host.CheckExternalNetwork, Status: "fail", Resource: &agentapi.DeployResource{Kind: "network", Name: missingNetworkName}},
		}}}}, nil
	}
	if a.held != nil && req.GetStack() == arcadeStack {
		return a.held.asks(req), nil
	}
	plan := &agentapi.DeployPlan{Stack: req.GetStack(), Action: req.GetAction().String(), Digest: "fixture-digest", Runs: a.held.planned(req.GetStack())}
	// A restart of this one waits for a job that has not run.
	if req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_RESTART && req.GetStack() == "homepage" {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: string(host.ReasonJobRequired), Job: "seed",
			Detail: "manual job \"seed\" has no successful run of its current revision: run `dill job seed` first"}}}, nil
	}
	if action := req.GetAction(); action == agentapi.DeployAction_DEPLOY_ACTION_UP || action == agentapi.DeployAction_DEPLOY_ACTION_UNSPECIFIED {
		plan.Images = &agentapi.PlanImages{Items: []*agentapi.PlannedImage{{Reference: fixtureUpdateImage, Pull: "missing", Services: []string{"web"}}}}
	}
	if a.rollback {
		if answer := rollbackPlan(req, plan); answer != nil {
			return answer, nil
		}
	}
	drift := req.GetRecipe().GetSnapshotId() == driftSnapshot
	// An update of "homepage": what it would pull, then what the pull changed.
	if req.GetStack() == "homepage" && req.GetPull() != agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED {
		web := &agentapi.DeployResource{Kind: "container", Name: "homepage-web", Service: "web"}
		if req.GetPull() == agentapi.PullPolicy_PULL_POLICY_ALWAYS {
			plan.Changes = []*agentapi.PlannedChange{
				{Resource: web, Verb: "none"},
				{Resource: &agentapi.DeployResource{Kind: "image", Name: fixtureUpdateImage}, Verb: "pull", Services: []string{"web"}},
			}
		} else {
			plan.Changes = []*agentapi.PlannedChange{{Resource: web, Verb: "recreate", Fields: []*agentapi.PlannedField{{Name: "image_id", Before: "1f0c9a7b44de", After: "9be2d1c03a5f"}}}}
		}
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
	}
	if req.GetAction() == agentapi.DeployAction_DEPLOY_ACTION_TEARDOWN {
		volume := &agentapi.PlannedChange{Resource: &agentapi.DeployResource{Kind: "volume", Name: req.GetStack() + "_data"}, Verb: "keep"}
		if req.GetDeleteVolumes() {
			volume.Verb = "remove"
		}
		plan.Changes = []*agentapi.PlannedChange{{Resource: &agentapi.DeployResource{Kind: "container", Name: req.GetStack() + "-web", Service: "web"}, Verb: "remove"}, volume}
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
	}
	if a := req.GetAction(); a == agentapi.DeployAction_DEPLOY_ACTION_JOB || a == agentapi.DeployAction_DEPLOY_ACTION_JOB_START {
		return fixtureJobPlan(req, plan), nil
	}
	switch {
	case drift && req.GetStack() == "observability":
		plan.Changes = []*agentapi.PlannedChange{{Resource: &agentapi.DeployResource{Kind: "container", Name: "observability-web", Service: "web"}, Verb: "none"}}
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
	case drift && req.GetStack() == "search":
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "secret_file_unavailable", Secrets: []*agentapi.SecretState{
			{Grant: &agentapi.SecretGrant{Name: "api-token", Mode: 0o400}, Status: "missing"},
		}}}}, nil
	}
	if req.GetStack() == boundStack {
		plan.Changes = boundPlan()
	} else if req.GetStack() == "homepage" {
		plan.Changes = []*agentapi.PlannedChange{{
			Resource: &agentapi.DeployResource{Kind: "container", Name: "fixture-web", Service: "fixture-web"}, Verb: "recreate",
			Fields: []*agentapi.PlannedField{{Name: "image", Before: "example/web:1", After: "example/web:2"}},
		}}
		plan.Hooks = []*agentapi.PlannedHook{
			{Phase: "beforeUp", Job: "migrate", Services: []string{"fixture-web"}},
			{Phase: "beforeUp", Job: "seed", Services: []string{"fixture-web"}, Manual: true},
		}
	} else {
		plan.Changes = []*agentapi.PlannedChange{{Resource: &agentapi.DeployResource{Kind: "container", Name: req.GetStack() + "-web", Service: "web"}, Verb: "create"}}
	}
	return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}, nil
}

// CheckImageUpdate answers that a newer image exists. No registry is asked.
func (fixtureAgent) CheckImageUpdate(context.Context, *agentapi.CheckImageUpdateRequest) (*agentapi.CheckImageUpdateResponse, error) {
	return &agentapi.CheckImageUpdateResponse{State: agentapi.UpdateState_UPDATE_STATE_AVAILABLE, Digest: "sha256:" + hexRun("9", 64), ImageId: "sha256:" + hexRun("1", 64)}, nil
}

// CheckRegistryLogin takes any login but the user name "refused". No registry
// is asked.
func (fixtureAgent) CheckRegistryLogin(_ context.Context, r *agentapi.CheckRegistryLoginRequest) (*agentapi.CheckRegistryLoginResponse, error) {
	if r.GetLogin().GetUsername() == "refused" {
		return &agentapi.CheckRegistryLoginResponse{State: agentapi.LoginState_LOGIN_STATE_REFUSED}, nil
	}
	return &agentapi.CheckRegistryLoginResponse{State: agentapi.LoginState_LOGIN_STATE_WORKS}, nil
}

const fixtureUpdateImage = "registry.example.com/synthetic/dashboard:stable"

// PullImage answers with a synthetic pull. Nothing is fetched.
func (fixtureAgent) PullImage(_ *agentapi.PullImageRequest, stream grpc.ServerStreamingServer[agentapi.PullImageResponse]) error {
	if err := stream.SendHeader(nil); err != nil {
		return err
	}
	for _, line := range []string{`{"status":"Pulling from synthetic"}`, `{"status":"Pull complete","id":"0123456789ab"}`} {
		if err := stream.Send(&agentapi.PullImageResponse{Progress: []byte(line + "\n")}); err != nil {
			return err
		}
	}
	return nil
}

// fixtureJobPlan answers a job: "migrate" runs, "seed" last ended with no
// known exit, so it needs the retry, and no other job exists.
func fixtureJobPlan(req *agentapi.DeployRequest, plan *agentapi.DeployPlan) *agentapi.PlanResponse {
	refuse := func(detail string) *agentapi.PlanResponse {
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "invalid_request", Detail: detail}}}
	}
	switch name := req.GetJobName(); {
	case name != "migrate" && name != "seed":
		return refuse("unknown job")
	case name == "seed" && !req.GetRetryJob():
		return refuse("job \"seed\" last outcome is unknown (container " + req.GetStack() + "-job-seed): check what it changed, then run `dill job seed --retry`")
	default:
		plan.Changes = []*agentapi.PlannedChange{{Resource: &agentapi.DeployResource{Kind: "job", Name: name}, Verb: "run"}}
		return &agentapi.PlanResponse{Answer: &agentapi.PlanResponse_Plan{Plan: plan}}
	}
}

// SecretRequirements grants a stack made from the PostgreSQL recipe its
// password, and every other one the same two.
func (fixtureAgent) SecretRequirements(_ context.Context, r *agentapi.SecretRequirementsRequest) (*agentapi.SecretRequirementsResponse, error) {
	grants := []*agentapi.SecretGrant{{Name: "api-token", Mode: 0o400}, {Name: "db-password", Mode: 0o400}}
	if strings.HasPrefix(r.GetStack(), "recipe-pg-") {
		grants = []*agentapi.SecretGrant{{Name: "pg-password", Mode: 0o400}}
	}
	return &agentapi.SecretRequirementsResponse{Answer: &agentapi.SecretRequirementsResponse_Grants{Grants: &agentapi.SecretGrants{Items: grants}}}, nil
}

func (a fixtureAgent) SecretStatus(_ context.Context, r *agentapi.SecretStatusRequest) (*agentapi.SecretStatusResponse, error) {
	states := &agentapi.SecretStates{}
	for _, g := range r.GetGrants() {
		status := "present"
		_, written := a.written.Load(r.GetStack() + "/" + g.GetName())
		if g.GetName() != "db-password" && !written && a.lacks(r.GetStack()) {
			status = "missing"
		}
		states.Items = append(states.Items, &agentapi.SecretState{Grant: g, Managed: written || g.GetName() == "db-password", Status: status})
	}
	return &agentapi.SecretStatusResponse{Answer: &agentapi.SecretStatusResponse_States{States: states}}, nil
}

// enableFixtureLocalDeploys makes this machine's stacks deploy through a
// synthetic agent served in this process, as Brine's own agent is, so the stack
// pages render as they do in Brine. It returns the deploy record store, where
// the fixtures seed history. With gitStacks, two Git stacks are added too, and
// with rollback the stacks "reports", whose plan cannot roll back, and "library".
// fixtureCheckout makes repo a checkout of a bare repository with something to
// commit: a changed file, one the editor made, and one it did not.
func fixtureCheckout(st *store.FSStore, name, repo, origin string) error {
	git := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %w: %s", args[0], err, out)
		}
		return nil
	}
	for _, args := range [][]string{
		{"init", "--quiet", "-b", "main"}, {"add", "."}, {"commit", "--quiet", "-m", "seed"},
		{"init", "--quiet", "--bare", "-b", "main", origin},
		{"remote", "add", "origin", origin}, {"push", "--quiet", "origin", "main"},
	} {
		if err := git(args...); err != nil {
			return err
		}
	}
	if err := st.WriteFile(idOf(name), "compose.pkl", fixturePkl(name)+"// edited\n"); err != nil {
		return err
	}
	if err := st.WriteFile(idOf(name), "extra.pkl", "// added in the editor\n"); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(repo, "data.db"), []byte("a container's\n"), 0o600)
}

func fixtureLocalDeploys(st *store.FSStore, deps deploys.Deps, dir string, gitStacks, rollback bool, jobRuns *heldRuns, eng *fixtureEngine, secrets *secretfiles.Manager, logins *registrylogin.Store, lacks func(stack string) bool) (func(), *deploys.Service, error) {
	if rollback {
		for _, name := range []string{rollbackRefusedStack, earlierStack, photosStack, musicStack} {
			recipe := fixturePkl(name)
			if name == photosStack || name == musicStack {
				recipe += "\n// expect { id = \"nas\" }\n"
			}
			if name == earlierStack {
				recipe += "\nlocal dbImage = \"" + fixtureVersionedImage + "\"\n"
			}
			if _, err := st.Create(name, recipe); err != nil {
				return nil, nil, err
			}
		}
	}
	if gitStacks {
		for _, name := range []string{localDeployGitStack, localAutoDeployStack} {
			repo, err := createGitStack(st, name, fixturePkl(name), &store.GitSource{URL: "https://example.invalid/fixture/" + name + ".git", Branch: "main", AutoDeploy: name == localAutoDeployStack})
			if err != nil {
				return nil, nil, err
			}
			if name == localDeployGitStack {
				if err = fixtureCheckout(st, name, repo, filepath.Join(dir, "origin.git")); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	if err := backdate(dir); err != nil {
		return nil, nil, err
	}
	access := func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
	host := fixtureAgent{held: jobRuns, rollback: rollback, down: eng.scenario == "unavailable", written: &sync.Map{}, lacks: lacks, Service: &agenthost.Service{Version: "fixture", Access: access, Engine: agentEngine{eng}, Kind: agentapi.EngineKind_ENGINE_KIND_DOCKER}, access: access}
	if eng.networks != nil {
		// A removal waits for no deploy, which needs a deployer to ask.
		host.EnableDeploy(&agenthost.Deploying{Deployer: idleDeployer{}, Snapshots: dir})
	}
	local, err := agentlink.ServeLocal(host, access, log.Printf)
	if err != nil {
		return nil, nil, err
	}
	records := hostdeploy.NewStore(filepath.Join(dir, "host-deploys"))
	hosts := &deploys.Hosts{Local: local.Client()}
	if rollback {
		if err := seedUnknownData(records); err != nil {
			local.Close()
			return nil, nil, err
		}
		if err := seedEarlierDeploys(records); err != nil {
			local.Close()
			return nil, nil, err
		}
	}
	seeded := rollback || eng.scenario == "compose"
	since := time.Now().Add(-12 * time.Minute)
	waits := func(s *store.Stack) ([]string, time.Time) {
		if !seeded || s.Name != photosStack {
			return nil, time.Time{}
		}
		return []string{"web"}, since
	}
	requests := hosttest.Requests(nil, records)
	requests.Secrets, requests.Login = secrets, logins.For
	deps.Requests, deps.Hosts, deps.Waits = requests, hosts, waits
	if seeded {
		deps.Checks = filepath.Join(dir, "update-checks.json")
	}
	service, err := deploys.New(deps)
	if err != nil {
		local.Close()
		return nil, nil, err
	}
	service.NoteAutoDeploy(idOf(localAutoDeployStack), deploys.AutoDeployStatus{Commit: "96ef05b", State: "refused", Reason: "plan_refused", At: time.Now().Add(-2 * time.Minute)})
	return local.Close, service, nil
}

// agentEngine gives the agent the engine reads it asks for beyond what the
// fixture engine already answers.
type agentEngine struct{ *fixtureEngine }

// ListImages also has the images the fixture's deploys ran and its snapshots were
// saved with; the expired safety copy's is gone. One still has a name.
func (e agentEngine) ListImages(ctx context.Context) ([]engine.ImageInfo, error) {
	images, err := e.fixtureEngine.ListImages(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range []string{"a", "b", "e"} {
		id := "sha256:" + hexRun(c, 64)
		image := engine.ImageInfo{ID: id[7:19], FullID: id}
		if c == "b" {
			image.Tags = []string{"registry.example.com/synthetic/web:0.9"}
		}
		images = append(images, image)
	}
	return images, nil
}

func (e agentEngine) ReadHostDetails(context.Context) (engine.HostDetails, error) {
	if e.scenario == "unavailable" {
		return engine.HostDetails{}, errors.New("fixture engine unavailable")
	}
	return engine.HostDetails{ID: "fixture", Version: "27.3.1", Hostname: "fixture", OperatingSystem: "Debian 12", Architecture: "amd64", CPUCount: 2, MemoryTotal: 4 << 30}, nil
}

func (e agentEngine) ReadContainerDetail(ctx context.Context, id string) (engine.ContainerDetail, error) {
	c, err := e.InspectContainer(ctx, id)
	if err != nil {
		return engine.ContainerDetail{}, err
	}
	return engine.ContainerDetail{ContainerInfo: *c}, nil
}

func (agentEngine) ReadPodmanStorage(context.Context) (string, uint32, error) {
	return "", 0, errors.New("not podman")
}
