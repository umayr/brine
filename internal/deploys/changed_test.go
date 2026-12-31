package deploys

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// fileChange is what the fake host plans for a bound file.
func fileChange(verb, name string) *agentapi.PlannedChange {
	return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "file", Name: name}}
}

// ships has the rig's host plan these files from now on.
func (r *rig) ships(verb string, names ...string) {
	r.host.Answer = func(*agentapi.DeployRequest) (out []*agentapi.PlannedChange) {
		for _, name := range names {
			out = append(out, fileChange(verb, name))
		}
		return out
	}
}

// planned is a plan of the stack as it is.
func (r *rig) planned(t *testing.T, id store.StackID) (*store.Stack, *hostdeploy.Record) {
	t.Helper()
	out, err := r.Plan(t.Context(), id, "admin", hostdeploy.ActionUp)
	if err != nil || out.Record == nil {
		t.Fatal(out.Record, err)
	}
	st, err := r.stacks.Get(id)
	testutil.OK(t, err)
	return st, out.Record
}

func (r *rig) counted(t *testing.T, id store.StackID, name string) (LineCount, bool) {
	t.Helper()
	st, err := r.stacks.Get(id)
	testutil.OK(t, err)
	// The source is read again, as it is after a save through Brine.
	r.sources = sourceCache{}
	n, ok := r.ChangedSinceDeploy(t.Context(), st)[name]
	return n, ok
}

// save writes a file of the workspace stack as the editor does, with history.
func (r *rig) save(t *testing.T, name, text string) {
	t.Helper()
	saved := r.deps.Versions.Saving(t.Context(), "web", "admin", history.Browser)
	testutil.OK(t, r.stacks.WriteFile("web", name, text))
	saved()
}

func TestChangedLinesSinceTheDeploy(t *testing.T) {
	r := newRig(t)
	if err := r.deps.Versions.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	r.save(t, "prometheus.yml", "a\nb\nc\n")
	r.save(t, "gone.yml", "x\n")
	r.ships("create", "prometheus.yml", "gone.yml")
	r.deploy(t)

	r.save(t, "prometheus.yml", "a\nB\nc\nd\n")
	r.save(t, "new.yml", "1\n2\n")
	r.ships("update", "prometheus.yml")
	st, plan := r.planned(t, "web")
	// A save after the plan is not in it.
	r.save(t, "prometheus.yml", "later\n")
	sides, ok := r.PlanFiles(t.Context(), st, plan)
	if !ok {
		t.Fatal("the sides are not known")
	}
	c := CompareFile(sides.Before["prometheus.yml"], sides.After["prometheus.yml"])
	if c.LineCount != (LineCount{2, 1}) || !sides.Shipped["gone.yml"] || sides.Shipped["new.yml"] {
		t.Fatal(c.LineCount, sides.Shipped)
	}
	// A restored version of the source changes no host.
	r.save(t, "prometheus.yml", "a\nB\nc\nd\n")
	if n, ok := r.counted(t, "web", "prometheus.yml"); !ok || n != (LineCount{2, 1}) {
		t.Fatal(n, ok)
	}
	if n, _ := r.counted(t, "web", "new.yml"); n != (LineCount{2, 0}) {
		t.Fatal(n)
	}
	if _, ok := r.counted(t, "web", "compose.pkl"); ok {
		t.Fatal("an unchanged file is counted")
	}

	// What a later request left decides whether the deploy is still the base.
	base := func() *hostdeploy.Record {
		all, err := r.Requests.Store.List("web")
		testutil.OK(t, err)
		for _, rec := range all {
			if rec.Succeeded() {
				return rec
			}
		}
		t.Fatal("no deploy")
		return nil
	}()
	for name, c := range map[string]struct {
		action  hostdeploy.Action
		outcome hostdeploy.Outcome
		result  string
		known   bool
	}{
		"failed, host unchanged":  {"up", hostdeploy.OutcomeFailed, `{"resources":[{"state":"not_attempted"}]}`, true},
		"failed, host changed":    {"up", hostdeploy.OutcomeFailed, `{"resources":[{"state":"done"}]}`, false},
		"unknown":                 {"up", hostdeploy.OutcomeUnknown, "", false},
		"running":                 {"up", hostdeploy.OutcomeRunning, "", false},
		"a down":                  {"down", hostdeploy.OutcomeSucceeded, "", false},
		"a restart":               {"restart", hostdeploy.OutcomeSucceeded, "", true},
		"a job that did not work": {"job", hostdeploy.OutcomeFailed, "", true},
	} {
		rec := hosttest.Record(base.Host, c.action, c.outcome, "workspace", "", 0, c.result)
		rec.Stack, rec.StackID, rec.EngineID, rec.CreatedAt = "web", "web", base.EngineID, time.Now()
		testutil.OK(t, r.Requests.Store.Save(rec))
		r.facts, r.counts = factsCache{}, countCache{}
		_, planKnown := r.PlanFiles(t.Context(), st, plan)
		_, counted := r.counted(t, "web", "prometheus.yml")
		if planKnown != c.known || counted != c.known {
			t.Errorf("%s: plan %v, tab %v, want %v", name, planKnown, counted, c.known)
		}
		testutil.OK(t, os.Remove(filepath.Join(r.records, "web", rec.RequestID+".json")))
		r.facts, r.counts = factsCache{}, countCache{}
	}

	// Without a history the deployed files are gone.
	r.versions, r.counts = nil, countCache{}
	if _, ok := r.PlanFiles(t.Context(), st, plan); ok {
		t.Fatal("known without a history")
	}
	if _, ok := r.counted(t, "web", "prometheus.yml"); ok {
		t.Fatal("counted without a history")
	}
}

func TestNoCountWhereAPlanFoundNothingToChange(t *testing.T) {
	r := newRig(t)
	if err := r.deps.Versions.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	r.save(t, "notes.yml", "a\n")
	r.ships("none", "compose.pkl")
	r.deploy(t)
	r.save(t, "notes.yml", "b\n")
	if _, ok := r.counted(t, "web", "notes.yml"); !ok {
		t.Fatal("not counted")
	}
	r.planned(t, "web")
	r.facts, r.counts = factsCache{}, countCache{}
	r.sources = sourceCache{}
	if r.Undeployed(r.stack(t)) {
		t.Fatal("the plan did not say that nothing changes")
	}
	if _, ok := r.counted(t, "web", "notes.yml"); ok {
		t.Fatal("counted although nothing is left to deploy")
	}
}

// The everyday flow of a stack from Git, whose clone is shallow: it is deployed,
// a plain file is pushed, the checkout pulls, and the plan is made.
func TestChangedLinesOfAPulledGitStack(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	run := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for name, folder := range map[string]string{"at the top": "", "in a folder": "apps/monitoring"} {
		t.Run(name, func(t *testing.T) {
			base := t.TempDir()
			origin, seed := filepath.Join(base, "origin.git"), filepath.Join(base, "seed")
			run(base, "init", "-q", "--bare", "-b", "main", origin)
			run(base, "clone", "-q", origin, seed)
			push := func(files map[string]string) {
				t.Helper()
				for file, text := range files {
					at := filepath.Join(seed, folder, file)
					testutil.OK(t, errors.Join(os.MkdirAll(filepath.Dir(at), 0o700), os.WriteFile(at, []byte(text), 0o600)))
				}
				run(seed, "add", "-A")
				run(seed, "commit", "-qm", "change")
				run(seed, "push", "-q", "origin", "HEAD:main")
			}
			push(map[string]string{"compose.pkl": "amends \"dill.pkl\"\n", "rules/disk.yml": "old\n"})
			// History before the clone, so that it is shallow.
			push(map[string]string{"prometheus.yml": "interval: 60s\n"})

			r := newRig(t)
			repo, err := r.stacks.RepoDir("g")
			testutil.OK(t, err)
			testutil.OK(t, os.MkdirAll(filepath.Dir(repo), 0o700))
			testutil.OK(t, r.git.Clone(t.Context(), "file://"+origin, "main", repo))
			source := &store.GitSource{URL: "file://" + origin, Branch: "main", Folder: folder}
			_, err = r.stacks.CreateFromGit("g", "", "g", source, "compose.pkl")
			testutil.OK(t, err)
			if _, err := os.Stat(filepath.Join(repo, ".git", "shallow")); err != nil {
				t.Fatal("the clone is not shallow:", err)
			}
			r.ships("create", "prometheus.yml", "rules/disk.yml")
			out, err := r.Run(t.Context(), "g", "admin", hostdeploy.ActionUp, "", nil)
			if err != nil || !out.Record.Succeeded() {
				t.Fatal(out.Record, err)
			}

			push(map[string]string{"prometheus.yml": "interval: 15s\nnew: true\n"})
			_, _, err = git.PullAndRecord(t.Context(), r.git, r.stacks, "g", repo, source)
			testutil.OK(t, err)
			r.ships("update", "prometheus.yml")
			st, plan := r.planned(t, "g")
			if plan.Revision == out.Record.Revision {
				t.Fatal("the pull moved nothing")
			}
			sides, ok := r.PlanFiles(t.Context(), st, plan)
			if !ok {
				t.Fatal("the deployed commit cannot be read after a pull")
			}
			if c := CompareFile(sides.Before["prometheus.yml"], sides.After["prometheus.yml"]); c.LineCount != (LineCount{2, 1}) {
				t.Fatal(c.LineCount)
			}
			if n, ok := r.counted(t, "g", "prometheus.yml"); !ok || n != (LineCount{2, 1}) {
				t.Fatal("tab", n, ok)
			}

			// An edit that is not committed is in the plan's side.
			testutil.OK(t, os.WriteFile(filepath.Join(repo, folder, "prometheus.yml"), []byte("interval: 5s\n"), 0o600))
			st, plan = r.planned(t, "g")
			sides, ok = r.PlanFiles(t.Context(), st, plan)
			if !ok || !strings.Contains(string(sides.After["prometheus.yml"].Data), "5s") {
				t.Fatal("uncommitted", ok)
			}

			// A folder over the bound is not read, so nothing is said of it.
			large := []byte(strings.Repeat("x\n", hostdeploy.MaxProjectFile/2))
			for i := range hostdeploy.MaxProject/hostdeploy.MaxProjectFile + 1 {
				testutil.OK(t, os.WriteFile(filepath.Join(repo, folder, "rules", fmt.Sprintf("%d.pkl", i)), large, 0o600))
			}
			run(repo, "add", "-A")
			if _, ok := r.PlanFiles(t.Context(), st, plan); ok {
				t.Fatal("compared a folder over the bound")
			}
			r.counts = countCache{}
			if _, ok := r.counted(t, "g", "prometheus.yml"); ok {
				t.Fatal("counted a folder over the bound")
			}
		})
	}
}

// What a move does to the records: a down, and another target. No deploy is
// recorded on the new one, so nothing is compared there, nor on the old one.
func TestNoCountAfterADownAndAChangedTarget(t *testing.T) {
	r := newRig(t)
	if err := r.deps.Versions.Available(t.Context()); err != nil {
		t.Skip(err)
	}
	r.save(t, "notes.yml", "a\n")
	r.ships("create", "notes.yml")
	r.deploy(t)
	r.save(t, "notes.yml", "b\n")
	if _, ok := r.counted(t, "web", "notes.yml"); !ok {
		t.Fatal("not counted")
	}
	if out, err := r.Run(t.Context(), "web", "admin", hostdeploy.ActionDown, "web", nil); err != nil || out.Record.Outcome != hostdeploy.OutcomeSucceeded {
		t.Fatal(out.Record, err)
	}
	for _, host := range []string{"h1", ""} {
		testutil.OK(t, r.stacks.SetHost("web", host))
		r.facts, r.counts = factsCache{}, countCache{}
		r.ships("update", "notes.yml")
		st, plan := r.planned(t, "web")
		if _, ok := r.PlanFiles(t.Context(), st, plan); ok {
			t.Fatalf("host %q: compared", host)
		}
		if _, ok := r.counted(t, "web", "notes.yml"); ok {
			t.Fatalf("host %q: counted", host)
		}
	}
}

// One file too large to compare leaves the counts of those beside it, also where
// the side that was deployed is read from its commit.
func TestChangedLinesBesideAFileTooLargeToKeep(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newRig(t)
	repo, err := r.stacks.RepoDir("g")
	testutil.OK(t, err)
	testutil.OK(t, os.MkdirAll(repo, 0o700))
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	write := func(name, text string) {
		t.Helper()
		testutil.OK(t, os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600))
	}
	run("init", "-q", "-b", "main")
	write("compose.pkl", "amends \"dill.pkl\"\n")
	write("small.yml", "a\n")
	write("big.yml", strings.Repeat("x\n", hostdeploy.MaxProject/2+1))
	run("add", "-A")
	run("commit", "-qm", "files")
	_, err = r.stacks.CreateFromGit("g", "", "g", &store.GitSource{URL: "file://" + repo, Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	r.ships("create", "small.yml")
	out, err := r.Run(t.Context(), "g", "admin", hostdeploy.ActionUp, "", nil)
	if err != nil || !out.Record.Succeeded() {
		t.Fatal(out.Record, err)
	}
	write("small.yml", "a\nb\n")
	r.ships("update", "small.yml")
	if n, ok := r.counted(t, "g", "small.yml"); !ok || n != (LineCount{1, 0}) {
		t.Fatal("tab", n, ok)
	}
	st, plan := r.planned(t, "g")
	sides, ok := r.PlanFiles(t.Context(), st, plan)
	if !ok || CompareFile(sides.Before["small.yml"], sides.After["small.yml"]).LineCount != (LineCount{1, 0}) {
		t.Fatal("plan", ok)
	}
	if c := CompareFile(sides.Before["big.yml"], sides.After["big.yml"]); c.Why != TooLarge {
		t.Fatal("the large one", c.Why)
	}
}
