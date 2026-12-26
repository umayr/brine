//go:build linux || darwin

package host

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/plan"
)

// admitted is a request that has not started, with a journal entry.
func admitted(t *testing.T, id string) (*applyRun, context.Context) {
	a, ctx := leftoverRun(t)
	pending, _, err := a.h.state.Admit(ctx, id, "fingerprint", "", "app", string(Up))
	if err != nil || pending == nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pending.Close() })
	a.pending, a.req, a.out = pending, ApplyRequest{RequestID: id, Request: Request{Action: Up, Stack: "app"}}, newEmitter(id, nil)
	return a, ctx
}

type readJob struct {
	enginetest.Empty
	image string
	err   error
}

func (j *readJob) InspectJob(context.Context, string) (orchestrator.JobState, error) {
	return orchestrator.JobState{ImageID: j.image}, j.err
}

// A job's result has the container it ran in and its image, its last one, and
// none that could not be read. Reading it never fails the job.
func TestJobImageID(t *testing.T) {
	t.Parallel()
	a, ctx := admitted(t, strings.Repeat("c", 32))
	it := &item{res: ResourceResult{Resource: Resource{Kind: JobRun, Name: "seed"}, Verb: VerbRun, State: ResourceNotAttempted}}
	a.items, a.byKey, a.jobIDs = []*item{it}, map[string]*item{key(JobRun, "seed"): it}, map[string]string{}
	spec := orchestrator.JobSpec{Labels: map[string]string{orchestrator.JobNameLabel: "seed"}}
	create := func(engine *readJob, createErr error) {
		t.Helper()
		_, err := a.createJob(ctx, engine, spec, func(context.Context) (string, error) { return "container", createErr })
		if !errors.Is(err, createErr) {
			t.Fatal(err)
		}
	}
	create(&readJob{image: "sha256:one"}, nil)
	if it.res.ImageID != "sha256:one" || it.res.ContainerID != "container" {
		t.Fatal(it.res)
	}
	// It stays through a failure or a cancel, which come after.
	a.with(func() { a.fail(it, ReasonJobFailed, errors.New("exited 1")) })
	if got := a.records(); got[0].ImageID != "sha256:one" || got[0].ContainerID != "container" {
		t.Fatal(got)
	}
	create(&readJob{image: "sha256:two"}, nil)
	if it.res.ImageID != "sha256:two" {
		t.Fatal("not the last attempt's:", it.res)
	}
	create(&readJob{err: errors.New("gone")}, nil)
	if it.res.ImageID != "" {
		t.Fatal("one that could not be read:", it.res)
	}
	create(&readJob{image: "sha256:three"}, errors.New("no"))
	if it.res.ImageID != "" || it.res.ContainerID != "" {
		t.Fatal("no container was made:", it.res)
	}
}

// A declined request keeps the checks that failed, whatever its reason, and
// Status and a repeat of the request give them back.
func TestDeclinedKeepsChecks(t *testing.T) {
	t.Parallel()
	for i, reason := range []Reason{ReasonCheckFailed, ReasonDataUnknown} {
		a, ctx := admitted(t, strings.Repeat(string(rune('d'+i)), 32))
		a.failed = []Check{{ID: CheckSnapshot, Status: CheckFail, Detail: "why it is refused",
			Resource: Resource{Kind: Snapshot, Name: "db", Service: "db"}}}
		if _, err := a.finish(ctx, &Error{Reason: reason, Checks: a.failed}); err == nil {
			t.Fatal(reason, "not declined")
		}
		got, err := a.h.Status(ctx, a.req.RequestID)
		if err != nil || got.Outcome != OutcomeDeclined || got.Reason != reason {
			t.Fatal(reason, got, err)
		}
		if len(got.Resources) != 1 || got.Resources[0].Reason != reason || got.Resources[0].State != ResourceNotAttempted ||
			!strings.Contains(got.Resources[0].Detail, "why it is refused") {
			t.Fatal(reason, got.Resources)
		}
		if detail := firstDetail(got); !strings.Contains(detail, "why it is refused") {
			t.Error(reason, detail)
		}
	}
}

type localImages struct{ orchestrator.Engine }

func (localImages) LocalImageID(_ context.Context, reference string, _ string) (string, error) {
	return "id of " + reference, nil
}

// An image only a snapshot's container runs is not one its service runs, and
// the digest still covers which it is.
func TestPlanImagesOfSnapshots(t *testing.T) {
	t.Parallel()
	cfg := &config.DillConfig{Services: map[string]*config.Service{
		"db":    {Image: "postgres", Snapshot: &config.Snapshot{Image: "tool", Save: []string{"dump"}}},
		"cache": {Image: "redis", Snapshot: &config.Snapshot{Image: "redis", Save: []string{"dump"}, PullPolicy: "missing"}},
		"files": {Image: "nginx"},
	}}
	out, err := images(context.Background(), localImages{}, cfg, Request{Action: Up})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	for _, image := range out {
		got[image.Reference] = [2]string{strings.Join(image.Services, " "), strings.Join(image.Snapshots, " ")}
	}
	want := map[string][2]string{"postgres": {"db", ""}, "tool": {"", "db"}, "redis": {"cache", "cache"}, "nginx": {"files", ""}}
	if len(got) != len(want) {
		t.Fatal(out)
	}
	for reference, w := range want {
		if got[reference] != w {
			t.Error(reference, got[reference])
		}
	}

	a, _ := leftoverRun(t)
	cfg.Files = &config.SecretFiles{}
	ev := &evaluated{cfg: cfg, stack: "app", request: Request{Action: Up, Stack: "app"}}
	var digests []string
	for _, image := range []string{"tool", "tool:2"} {
		cfg.Services["db"].Snapshot.Image = image
		p, err := a.h.review(ev, "DAEMON", &plan.Plan{}, observed{})
		if err != nil {
			t.Fatal(err)
		}
		digests = append(digests, p.Digest)
	}
	if digests[0] == digests[1] {
		t.Error("the snapshot's image is not in the digest")
	}
}
