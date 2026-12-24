package agenthost

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// draftDeployer plans drafts and looks at what it is given while it does.
type draftDeployer struct {
	*fakeDeployer
	drafts bool
	plan   func(host.Request) (host.Plan, error)
}

func (d *draftDeployer) Info(context.Context) (host.Info, error) {
	return host.Info{API: host.APIVersion, Actions: []host.Action{host.Up}, Drafts: d.drafts}, nil
}

func (d *draftDeployer) Plan(_ context.Context, r host.Request) (host.Plan, error) { return d.plan(r) }

func sendDraft(t *testing.T, c agentapi.HostServiceClient, begin *agentapi.PlanDraftBegin, data []byte, sum []byte) (*agentapi.PlanDraftResponse, error) {
	t.Helper()
	stream, err := c.PlanDraft(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []*agentapi.PlanDraftRequest{
		{Part: &agentapi.PlanDraftRequest_Begin{Begin: begin}},
		{Part: &agentapi.PlanDraftRequest_Chunk{Chunk: data}},
		{Part: &agentapi.PlanDraftRequest_End{End: &agentapi.UploadEnd{Sha256: sum}}},
	} {
		if stream.Send(m) != nil {
			break // the answer says why
		}
	}
	return stream.CloseAndRecv()
}

// tree lists everything under dir.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	if err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		out = append(out, p)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPlanDraftLeavesNothingBehind(t *testing.T) {
	for _, exists := range []bool{false, true} {
		c, fake, service, snapshots := deploying(t)
		base := t.TempDir()
		folder := filepath.Join(base, "app")
		if exists {
			if err := os.Mkdir(folder, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		var got host.Request
		d := &draftDeployer{fakeDeployer: fake, drafts: true, plan: func(r host.Request) (host.Plan, error) {
			got = r
			text, err := os.ReadFile(filepath.Join(r.Recipe.Root, "compose.pkl"))
			if err != nil || string(text) != "draft" {
				t.Errorf("the draft is not there: %q %v", text, err)
			}
			// A recipe can learn its address, which ends as a deploy's does.
			sum := sha256.Sum256(archive(t, [2]string{"compose.pkl", "draft"}))
			if want := filepath.Join(filepath.Base(snapshots), "app", snapshotID("app", sum[:], 0)); !strings.HasSuffix(r.Recipe.Root, "/"+want) {
				t.Errorf("%s does not end in %s", r.Recipe.Root, want)
			}
			if info, err := os.Stat(r.Recipe.BindRoot); err != nil || !info.IsDir() {
				t.Errorf("BindRoot %q: %v", r.Recipe.BindRoot, err)
			}
			return host.Plan{Stack: r.Stack, Action: r.Action, Digest: "applicable", UncheckedSecrets: []string{"db"},
				Checks: []host.Check{{ID: host.CheckBindSource, Status: host.CheckUnknown, Resource: host.Resource{Kind: host.Bind, Name: filepath.Join(r.Recipe.BindRoot, "data")}}}}, nil
		}}
		service.EnableDeploy(&Deploying{Deployer: d, Snapshots: snapshots, ShipBinds: true,
			BindRoot: func(string) (string, error) { t.Error("BindRoot makes the folder"); return folder, nil },
			BindPath: func(stack string) (string, error) { return filepath.Join(base, stack), nil }})
		before := tree(t, base)
		data := archive(t, [2]string{"compose.pkl", "draft"})
		sum := sha256.Sum256(data)
		answer, err := sendDraft(t, c, &agentapi.PlanDraftBegin{Stack: "app", Entrypoint: "compose.pkl", Variables: map[string]string{"A": "1"}}, data, sum[:])
		if err != nil {
			t.Fatal(err)
		}
		plan := answer.GetPlan()
		if !got.Draft || got.Action != host.Up || !got.Recipe.ShipBinds || got.Recipe.Variables["A"] != "1" {
			t.Errorf("Dill was asked %+v", got)
		}
		if plan.GetDigest() != "" || !slices.Equal(plan.GetUncheckedSecrets(), []string{"db"}) {
			t.Errorf("got %v", plan)
		}
		if name := plan.GetChecks().GetItems()[0].GetResource().GetName(); name != filepath.Join(folder, "data") {
			t.Errorf("the check names %q", name)
		}
		if after := tree(t, base); !slices.Equal(before, after) {
			t.Errorf("the folder for bind mounts had %v and has %v", before, after)
		}
		if left := tree(t, snapshots); !slices.Equal(left, []string{snapshots, filepath.Join(snapshots, ".incoming")}) {
			t.Errorf("left %v", left)
		}
	}
}

func TestPlanDraftRefusals(t *testing.T) {
	c, fake, service, snapshots := deploying(t)
	d := &draftDeployer{fakeDeployer: fake, drafts: true, plan: func(host.Request) (host.Plan, error) {
		return host.Plan{}, &host.Error{Reason: host.ReasonEvaluationFailed, Detail: "needs the network"}
	}}
	enable := func(change func(*Deploying)) {
		out := &Deploying{Deployer: d, Snapshots: snapshots}
		change(out)
		service.EnableDeploy(out)
	}
	enable(func(*Deploying) {})
	data := archive(t, [2]string{"compose.pkl", "draft"})
	sum := sha256.Sum256(data)
	begin := &agentapi.PlanDraftBegin{Stack: "app", Entrypoint: "compose.pkl"}
	answer, err := sendDraft(t, c, begin, data, sum[:])
	if err != nil || answer.GetRefusal().GetDetail() != "needs the network" {
		t.Fatal(answer, err)
	}
	reason := func(want agentapi.Reason, begin *agentapi.PlanDraftBegin, data, sum []byte) {
		t.Helper()
		if _, err := sendDraft(t, c, begin, data, sum); agentapi.ReasonOf(err) != want {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	reason(agentapi.ReasonInvalidArgument, &agentapi.PlanDraftBegin{Stack: "../app"}, data, sum[:])
	reason(agentapi.ReasonInvalidArgument, begin, data, make([]byte, 32))
	escape := archive(t, [2]string{"../compose.pkl", "draft"})
	escaped := sha256.Sum256(escape)
	reason(agentapi.ReasonInvalidArgument, begin, escape, escaped[:])
	d.plan = func(host.Request) (host.Plan, error) { return host.Plan{}, errors.New("broken") }
	reason(agentapi.ReasonInternal, begin, data, sum[:])

	// A Dill, or a set up, that cannot promise it plans none.
	d.plan = func(host.Request) (host.Plan, error) {
		t.Error("the draft was planned")
		return host.Plan{}, nil
	}
	enable(func(x *Deploying) { x.BindRoot = func(string) (string, error) { return t.TempDir(), nil } })
	reason(agentapi.ReasonUnsupported, begin, data, sum[:])
	enable(func(*Deploying) {})
	described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
	if err != nil || !described.GetDeploy().GetPlanDrafts() {
		t.Error("drafts are not offered: ", described, err)
	}
	d.drafts = false
	reason(agentapi.ReasonUnsupported, begin, data, sum[:])
	if described, err = c.Describe(t.Context(), &agentapi.DescribeRequest{}); err != nil || described.GetDeploy().GetPlanDrafts() {
		t.Error("drafts are offered: ", described, err)
	}
	for _, name := range tree(t, snapshots) {
		if strings.Contains(name, "draft-") {
			t.Errorf("%s is left", name)
		}
	}
}

// A draft that takes too long ends, and meanwhile no other is evaluated.
func TestPlanDraftIsShortAndOneRunsAtATime(t *testing.T) {
	if draftTimeout > 45*time.Second {
		t.Error("a draft may take", draftTimeout)
	}
	old := draftTimeout
	draftTimeout = 500 * time.Millisecond
	defer func() { draftTimeout = old }()
	c, fake, service, snapshots := deploying(t)
	service.EnableDeploy(&Deploying{Deployer: &hangingDrafts{fakeDeployer: fake}, Snapshots: snapshots})
	data := archive(t, [2]string{"compose.pkl", "draft"})
	sum := sha256.Sum256(data)
	started := time.Now()
	reasons := make([]agentapi.Reason, 3)
	var all sync.WaitGroup
	for i := range reasons {
		all.Go(func() {
			_, err := sendDraft(t, c, &agentapi.PlanDraftBegin{Stack: "app", Entrypoint: "compose.pkl"}, data, sum[:])
			reasons[i] = agentapi.ReasonOf(err)
		})
	}
	all.Wait()
	busy := 0
	for _, r := range reasons {
		if r == agentapi.ReasonBusy {
			busy++
		}
	}
	if busy != 2 {
		t.Errorf("%d of three were refused: %v", busy, reasons)
	}
	if took := time.Since(started); took > 10*time.Second {
		t.Error("they took", took)
	}
}

// hangingDrafts plans until it is stopped.
type hangingDrafts struct{ *fakeDeployer }

func (*hangingDrafts) Info(context.Context) (host.Info, error) {
	return host.Info{API: host.APIVersion, Actions: []host.Action{host.Up}, Drafts: true}, nil
}

func (*hangingDrafts) Plan(ctx context.Context, _ host.Request) (host.Plan, error) {
	<-ctx.Done()
	return host.Plan{}, &host.Error{Reason: host.ReasonTimeout}
}
