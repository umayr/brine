//go:build integration

package integration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// An update is gone back from and forward again by recorded image IDs, with
// nothing pulled, while Dill keeps one replaced image.
func TestHostApplyRecordedImages(t *testing.T) {
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) { o.KeepImages = 1 })
	tag := fmt.Sprintf("localhost/dill-it-pinned:%d", time.Now().UnixNano())
	var built, names []string
	// Registered after the fixture's clean-up, so run before it: the stack is
	// taken down here, then what was built goes by ID.
	t.Cleanup(func() {
		_, _ = runEngineRaw(t, f.env, "rm", "-f", f.stack+"_web", f.stack+"-job-seed")
		for _, name := range append(names, tag) {
			_, _ = runEngineRaw(t, f.env, "rmi", name)
		}
		for _, id := range built {
			_, _ = runEngineRaw(t, f.env, "rmi", "-f", id)
		}
	})
	// Each image keeps a name of its own while the shared tag moves: Docker's
	// containerd store drops an image whose only name a build takes away.
	nameOf := map[string]string{}
	build := func(dockerfile string) string {
		t.Helper()
		dir := t.TempDir()
		for name, body := range map[string]string{"Dockerfile": dockerfile, "stamp": fmt.Sprint(time.Now().UnixNano())} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		name := fmt.Sprintf("%s-%d", tag, len(names))
		names = append(names, name)
		runEngine(t, f.env, "build", "-q", "-t", name, dir)
		runEngine(t, f.env, "tag", name, tag)
		id := runEngine(t, f.env, "image", "inspect", "--format", "{{.Id}}", tag)
		built = append(built, id)
		nameOf[id] = name
		return id
	}
	version := func(v string) string {
		return build("FROM " + applyImage + "\nCOPY stamp /stamp\nENV V=" + v + "\n")
	}
	web := strings.Replace(sleeper(`hooks { beforeUp { new { job = "seed" } } }`), applyImage, tag, 1)
	f.recipeWith(fmt.Sprintf(`jobs { ["seed"] { image = %q; command = List("true") } }`, tag), map[string]string{"web": web})
	request := f.request()
	request.Recipe.Variables = map[string]string{"VALUE": "x"}

	bare := func(id string) string { return strings.TrimPrefix(id, "sha256:") }
	up := func(r host.Request) host.Result {
		t.Helper()
		res, err := f.apply(r, f.plan(r))
		if err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal("up:", err, failureDetail(err), res)
		}
		return res
	}
	running := func() string {
		t.Helper()
		return bare(runEngine(t, f.env, "inspect", "--format", "{{.Image}}", f.stack+"_web"))
	}
	kept := func() []string {
		t.Helper()
		out := runEngine(t, f.env, "image", "ls", "--no-trunc", "--format", "{{.Repository}} {{.ID}}")
		var ids []string
		for _, line := range strings.Split(out, "\n") {
			if repository, id, ok := strings.Cut(line, " "); ok && repository == orchestrator.KeptRepository(f.stack, "web") {
				ids = append(ids, bare(id))
			}
		}
		return ids
	}
	recorded := func(id string) host.Request {
		r := request
		r.Images = map[string]string{"web": id}
		r.JobImages = map[string]string{"seed": id}
		return r
	}

	v1 := version("1")
	deployed := up(request)
	first := serviceResult(deployed, "web").ImageID
	if bare(first) != bare(v1) {
		t.Fatal("recorded", first, "built", v1)
	}
	// The job's, from its container, is what going back to it runs, as it is.
	seeded := resultOf(deployed, host.JobRun, "seed").ImageID
	if bare(seeded) != bare(v1) {
		t.Fatal("the job recorded", seeded, "built", v1)
	}
	v2 := version("2")
	res := up(request)
	if running() != bare(v2) || !slices.Contains(kept(), bare(v1)) {
		t.Fatal(running(), kept())
	}
	if !slices.ContainsFunc(res.Resources, func(r host.ResourceResult) bool {
		return r.Resource.Kind == host.Image && r.Verb == host.VerbKeep && bare(r.ImageID) == bare(v1)
	}) {
		t.Fatal("the result does not say what was tagged:", res.Resources)
	}

	// Refused before anything changes.
	for name, test := range map[string]struct {
		request host.Request
		reason  host.Reason
	}{
		"an image that is not here": {recorded(strings.Repeat("0", 64)), host.ReasonImageUnavailable},
		"a hook job without one":    {func() host.Request { r := recorded(v1); r.JobImages = nil; return r }(), host.ReasonInvalidRequest},
	} {
		_, err := f.h.Plan(f.ctx, test.request)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != test.reason || running() != bare(v2) {
			t.Fatal(name, err, failureDetail(err))
		}
	}

	// v1, v2, v1, v2 with a limit of one: each step keeps what it replaced.
	back := recorded(v1)
	back.JobImages = map[string]string{"seed": seeded}
	if job := resultOf(up(back), host.JobRun, "seed"); job == nil || bare(job.ImageID) != bare(v1) || running() != bare(v1) || !slices.Contains(kept(), bare(v2)) {
		t.Fatal("going back:", job, running())
	}
	for _, step := range []struct{ to, from string }{{v2, v1}, {v1, v2}} {
		up(recorded(step.to))
		if running() != bare(step.to) || !slices.Contains(kept(), bare(step.from)) {
			t.Fatal("to", step.to, "running", running(), "kept", kept())
		}
	}
	// Back on v1 while the tag holds v2, the next normal plan shows it.
	up(recorded(v1))
	p := f.plan(request)
	if !slices.ContainsFunc(p.Changes, func(c host.Change) bool { return c.Resource.Service == "web" && c.Verb == host.VerbRecreate }) {
		t.Fatal(p.Changes)
	}
	up(request)
	v3 := version("3")
	up(request)
	if got := kept(); running() != bare(v3) || !slices.Contains(got, bare(v2)) || slices.Contains(got, bare(v1)) {
		t.Fatal(running(), got)
	}

	// An image that cannot start: the previous container comes back, and the
	// tag made for this request goes. Rollback takes no lifecycle jobs.
	f.recipeWith("", map[string]string{"web": strings.Replace(sleeper(""), applyImage, tag, 1)})
	up(request)
	broken := build("FROM scratch\nCOPY stamp /stamp\n")
	goBroken := func() host.Result {
		t.Helper()
		back := request
		back.Images = map[string]string{"web": broken}
		back.Rollback = true
		res, err := f.apply(back, f.plan(back))
		if err == nil || res.Outcome != host.OutcomeFailed {
			t.Fatal("going to a broken image:", err, failureDetail(err), res)
		}
		if running() != bare(v3) {
			t.Fatal(running(), "after", res)
		}
		return res
	}
	before := kept()
	goBroken()
	if got := kept(); !slices.Equal(got, before) {
		t.Fatal(got, before)
	}
	// Without another name the engine does not let the tag go: it stays, and
	// the result says so. The shared tag holds v3 while its own name goes.
	runEngine(t, f.env, "tag", nameOf[v3], tag)
	runEngine(t, f.env, "rmi", nameOf[v3])
	runEngine(t, f.env, "tag", nameOf[broken], tag)
	res = goBroken()
	if !slices.ContainsFunc(res.Resources, func(r host.ResourceResult) bool {
		return r.Resource.Kind == host.Image && bare(r.ImageID) == bare(v3) &&
			r.Verb == host.VerbKeep && r.State == host.ResourceKept && r.Detail != ""
	}) {
		t.Fatal("the result does not say the tag stayed:", res.Resources)
	}
	if got := kept(); !slices.Contains(got, bare(v3)) || len(got) != len(before)+1 {
		t.Fatal(got, before)
	}

	down := f.removal(host.Teardown, true)
	if res, err := f.apply(down, f.plan(down)); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("teardown:", err, failureDetail(err), res)
	}
	if got := kept(); slices.Contains(got, bare(v2)) || slices.Contains(got, bare(v3)) {
		t.Fatal("teardown left tags:", got)
	}
}
