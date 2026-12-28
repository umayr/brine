package hostdeploy_test

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"

	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
)

// TestPairedStopAndDown drives stop and down through a real agent and Dill's
// host package on a throwaway engine: with the project, without it (its files
// unreadable), and with a project the host cannot evaluate. A down leaves the
// network where Dill keeps it and says so; nothing about that is a failure.
//
// Same setup as TestPairedHostFlow.
func TestPairedStopAndDown(t *testing.T) {
	t.Parallel()
	rig := startPaired(t)
	suffix := fmt.Sprintf("%d", time.Now().UnixNano()%1_000_000)
	names := map[string]string{"a": "b4c-a-" + suffix, "b": "b4c-b-" + suffix, "c": "b4c-c-" + suffix, "d": "b4c-d-" + suffix, "e": "b4c-e-" + suffix}
	t.Cleanup(func() {
		hosttest.RemoveStacks(t, rig.address, names["a"], names["b"], names["c"], names["d"], names["e"])
	})
	schema, err := os.ReadFile(filepath.Join(dillDir(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	project := func(main string) hostdeploy.Source {
		return hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) {
			files := map[string]string{"dill.pkl": string(schema), "main.pkl": main}
			return hostdeploy.ArchiveFiles([]string{"dill.pkl", "main.pkl"}, func(n string) (string, error) { return files[n], nil })
		}}
	}
	good := fmt.Sprintf("amends \"dill.pkl\"\nengine = %q\nservices {\n  [\"web\"] {\n    image = \"docker.io/library/alpine:3.22\"\n    restart = \"no\"\n    command { \"sleep\"; \"3600\" }\n  }\n}\n", rig.kindName)
	svc := hostdeploy.Bare(t, rig.manager, hostdeploy.NewStore(t.TempDir()), nil)
	ctx := t.Context()

	// other is a Brine that never saw these stacks: what it brings up was not
	// deployed by svc, as if it had been started with the Dill CLI.
	other := hostdeploy.Bare(t, rig.manager, hostdeploy.NewStore(t.TempDir()), nil)
	runOn := func(svc *hostdeploy.Service, stack store.StackID, action hostdeploy.Action, src hostdeploy.Source) *hostdeploy.Record {
		t.Helper()
		// As a person does: plan, read the review, confirm, wait.
		in := hostdeploy.PlanInput{Stack: stack, Host: rig.hostID, Actor: "owner", Entrypoint: "main.pkl", Action: action, Source: src}
		rec, err := svc.Plan(ctx, in)
		if err != nil {
			t.Fatalf("%s %s plan: %v", stack, action, err)
		}
		runs, err := svc.Apply(ctx, hostdeploy.ApplyInput{Stack: stack, RequestID: rec.RequestID, Host: rig.hostID, Actor: "owner", TakeOver: rec.TakeOver})
		if err != nil {
			t.Fatalf("%s %s apply: %v", stack, action, err)
		}
		for from := 0; ; {
			p := runs.Wait(ctx, from)
			if p.Done {
				break
			}
			from = p.Next
		}
		done, err := svc.Store.Load(stack, rec.RequestID)
		if err != nil || !done.Final() {
			t.Fatalf("%s %s: %+v %v", stack, action, done, err)
		}
		return done
	}
	run := func(stack store.StackID, action hostdeploy.Action, src hostdeploy.Source) *hostdeploy.Record {
		t.Helper()
		return runOn(svc, stack, action, src)
	}
	state := func(stack string) []string {
		docker, err := client.NewClientWithOpts(client.WithHost(rig.address), client.WithAPIVersionNegotiation())
		if err != nil {
			t.Fatal(err)
		}
		defer docker.Close()
		list, err := docker.ContainerList(ctx, container.ListOptions{All: true, Filters: filters.NewArgs(filters.Arg("label", "dill.stack="+stack))})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, c := range list {
			out = append(out, c.State)
		}
		return out
	}
	for key, stack := range names {
		owner := svc
		if key == "e" {
			owner = other
		}
		if rec := runOn(owner, store.StackID(stack), "up", project(good)); rec.Outcome != "succeeded" {
			t.Fatalf("%s up: %+v", stack, rec)
		}
		if got := state(stack); len(got) != 1 || got[0] != "running" {
			t.Fatalf("%s after up: %v", stack, got)
		}
	}
	// The review of an earlier plan is not left behind to be confused with these.
	for key, stack := range names {
		if key == "e" {
			continue
		}
		if recs, _ := svc.Store.List(store.StackID(stack)); len(recs) != 1 {
			t.Fatalf("%s records: %d", stack, len(recs))
		}
	}

	// A stack Brine never deployed: the review says so, asks for nothing, and the
	// down acts on that stack's containers alone.
	if rec := run(store.StackID(names["e"]), "down", project(good)); rec.Outcome != "succeeded" || !rec.NotDeployedByBrine || rec.TakeOver {
		t.Fatalf("down of a stack Brine did not deploy: %+v", rec)
	}
	if got := state(names["e"]); len(got) != 0 {
		t.Fatalf("e after down: %v", got)
	}
	for key, stack := range names {
		if key != "e" {
			if got := state(stack); len(got) != 1 {
				t.Fatalf("%s was touched by the down of e: %v", stack, got)
			}
		}
	}

	// Stop with the project.
	if rec := run(store.StackID(names["a"]), "stop", project(good)); rec.Outcome != "succeeded" || rec.Fallback != "" {
		t.Fatalf("stop with the project: %+v", rec)
	}
	if got := state(names["a"]); len(got) != 1 || got[0] != "exited" {
		t.Fatalf("a after stop: %v", got)
	}
	// Stop without it.
	unreadable := hostdeploy.Source{Kind: "workspace", Archive: func() (io.ReadCloser, error) { return nil, os.ErrNotExist }}
	if rec := run(store.StackID(names["b"]), "stop", unreadable); rec.Outcome != "succeeded" || rec.Fallback != hostdeploy.FallbackSource {
		t.Fatalf("stop without the project: %+v", rec)
	}
	if got := state(names["b"]); len(got) != 1 || got[0] != "exited" {
		t.Fatalf("b after stop: %v", got)
	}
	// Down with the project, down without it, and down with a project the host
	// cannot evaluate.
	check := func(stack string, rec *hostdeploy.Record, fallback hostdeploy.Fallback) {
		t.Helper()
		if rec.Outcome != "succeeded" || rec.Fallback != fallback {
			t.Fatalf("%s down: %+v", stack, rec)
		}
		if got := state(stack); len(got) != 0 {
			t.Fatalf("%s containers after down: %v", stack, got)
		}
		res := hostdeploy.ResultOf(rec)
		for _, r := range res.GetResources() {
			t.Logf("%s down: %s %s %s %s", stack, r.GetResource().GetKind(), r.GetResource().GetName(), r.GetVerb(), r.GetState())
			if r.GetState() == "failed" {
				t.Fatalf("%s: %s %s failed: %s", stack, r.GetResource().GetKind(), r.GetResource().GetName(), r.GetReason())
			}
		}
	}
	check(names["a"], run(store.StackID(names["a"]), "down", project(good)), "")
	check(names["b"], run(store.StackID(names["b"]), "down", unreadable), hostdeploy.FallbackSource)
	check(names["c"], run(store.StackID(names["c"]), "down", project("amends \"dill.pkl\"\nservices { [\"web\"] { image = 1 + \"x\"; restart = \"no\" } }\n")), hostdeploy.FallbackEvaluate)
	// The one that was never stopped can be stopped without a project and then
	// taken down, and the host's record of each is final.
	if rec := run(store.StackID(names["d"]), "stop", unreadable); rec.Outcome != "succeeded" {
		t.Fatalf("d stop: %+v", rec)
	}
	check(names["d"], run(store.StackID(names["d"]), "down", unreadable), hostdeploy.FallbackSource)
}
