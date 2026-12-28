package server

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
	"github.com/umayr/brine/internal/webhooks"
)

// syncedStack makes the rig's "example" a Git stack whose remote is one commit
// ahead, and returns the trigger that syncs it.
func syncedStack(t *testing.T, s *Server) webhooks.Trigger {
	t.Helper()
	origin := filepath.Join(t.TempDir(), "origin")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	recipe := filepath.Join(origin, "compose.pkl")
	git("init", "-q", "-b", "main", origin)
	testutil.Write(t, recipe, "config { engine = \"docker\" }\n")
	git("-C", origin, "add", ".")
	git("-C", origin, "commit", "-qm", "first")
	testutil.OK(t, s.Stacks.Delete("example"))
	repo := testutil.Repo(t, s.Stacks, "example")
	testutil.OK(t, os.MkdirAll(filepath.Dir(repo), 0o700))
	git("clone", "-q", origin, repo)
	stack, err := s.Stacks.CreateFromGit("example", "", "example", &store.GitSource{URL: origin, Branch: "main"}, "compose.pkl")
	testutil.OK(t, err)
	testutil.Write(t, recipe, "config { engine = \"docker\" }\n// next\n")
	git("-C", origin, "commit", "-qam", "next")
	d := s.webhookDispatcher.(*webhookDispatcher)
	return webhooks.Trigger{Name: "sync", StackID: webhookStackID(stack), TargetID: d.localTargetID(), Action: "git-sync", Enabled: true}
}

// A sync waits for whatever holds the stack, here and on a paired host, and
// leaves its checkout alone when that takes too long: a plan reads the checkout
// under the same lock.
func TestGitSyncTakesTheStacksLock(t *testing.T) {
	for _, host := range []string{"", "h1"} {
		t.Run("host="+host, func(t *testing.T) {
			s, d, _, _ := hostAutomationRig(t)
			tr := syncedStack(t, s)
			testutil.OK(t, s.Stacks.SetHost("example", host))
			if host != "" {
				tr.TargetID = hostTargetID(host)
			}
			before, err := s.Stacks.ReadPkl("example")
			testutil.OK(t, err)
			unlock, err := s.deploys.Lock(t.Context(), "example")
			testutil.OK(t, err)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			got := d.Execute(ctx, tr, webhooks.IncomingRequest{ID: "busy"})
			after, err := s.Stacks.ReadPkl("example")
			unlock()
			testutil.OK(t, err)
			if got.Status != "rejected" || got.Reason != "stack_busy" || after != before {
				t.Fatalf("while the stack was held: %+v, changed %v", got, after != before)
			}
			if got = run(d, tr, "free"); got.Status != "completed" || got.Outcome != "success" {
				t.Fatalf("once it was free: %+v", got)
			}
			if after, _ = s.Stacks.ReadPkl("example"); after == before {
				t.Fatal("the checkout was not pulled")
			}
		})
	}
}

// Why a trigger was refused is read by people, in Activity and in a request's
// record, whichever target the trigger has and whether or not it can deploy.
func TestRefusalReasonsOfTriggers(t *testing.T) {
	const here, paired, elsewhere = "here", "h1", "elsewhere"
	for name, c := range map[string]struct {
		target string // of the trigger
		host   string // of the stack
		action string
		off    bool // Brine's own agent does not run
		recipe string
		gone   bool // no such stack
		git    bool // a Git stack whose remote cannot be read
		want   string
	}{
		"plan, local deploys off":       {target: here, action: "plan", off: true, want: "local_deploys_off"},
		"deploy, local deploys off":     {target: here, action: "deploy", off: true, want: "local_deploys_off"},
		"start, local deploys off":      {target: here, action: "start", off: true, want: "local_deploys_off"},
		"stop, local deploys off":       {target: here, action: "stop", off: true, want: "local_deploys_off"},
		"restart, local deploys off":    {target: here, action: "restart", off: true, want: "local_deploys_off"},
		"update, local deploys off":     {target: here, action: "update", off: true, want: "admission_denied"},
		"backup, local deploys off":     {target: here, action: webhooks.ActionBackup, off: true, want: "admission_denied"},
		"rule, local deploys off":       {target: here, action: webhooks.ActionAutoUpdate, off: true, want: "admission_denied"},
		"another engine, deploys off":   {target: here, action: "deploy", off: true, recipe: "config { engine = \"podman\" }\n", want: "admission_denied"},
		"another engine":                {target: here, action: "deploy", recipe: "config { engine = \"podman\" }\n", want: "admission_denied"},
		"moved to a host":               {target: here, host: paired, action: "deploy", want: "trigger_target_changed"},
		"moved to a host, deploys off":  {target: here, host: paired, action: "deploy", off: true, want: "trigger_target_changed"},
		"moved here":                    {target: paired, action: "deploy", want: "trigger_target_changed"},
		"moved here, sync":              {target: paired, action: "git-sync", want: "trigger_target_changed"},
		"moved to another host":         {target: "h2", host: paired, action: "stop", want: "trigger_target_changed"},
		"a target that is gone":         {target: elsewhere, action: "deploy", want: "admission_denied"},
		"a target that is gone, moved":  {target: elsewhere, host: paired, action: "deploy", want: "trigger_target_changed"},
		"a target that is gone, sync":   {target: elsewhere, action: "git-sync", want: "admission_denied"},
		"no such stack":                 {target: here, action: "deploy", gone: true, want: "admission_denied"},
		"no such stack, deploys off":    {target: here, action: "deploy", off: true, gone: true, want: "admission_denied"},
		"no such stack on a host":       {target: paired, host: paired, action: "deploy", gone: true, want: "admission_denied"},
		"sync of a workspace":           {target: here, action: "git-sync", want: "admission_denied"},
		"sync of a workspace on a host": {target: paired, host: paired, action: "git-sync", want: "admission_denied"},
		"sync that cannot pull":         {target: here, action: "git-sync", git: true, want: "admission_denied"},
		"an unknown action":             {target: here, action: "teardown", want: "admission_denied"},
		"an unknown action on a host":   {target: paired, host: paired, action: "teardown", want: "admission_denied"},
	} {
		t.Run(name, func(t *testing.T) {
			s, d, host, tr := hostAutomationRig(t)
			if c.git {
				tr = syncedStack(t, s)
				testutil.Write(t, filepath.Join(testutil.Repo(t, s.Stacks, "example"), "compose.pkl"), "// not committed\n")
			}
			testutil.OK(t, s.Stacks.SetHost("example", c.host))
			if c.recipe != "" {
				_, err := s.Stacks.Update("example", c.recipe)
				testutil.OK(t, err)
			}
			if c.off {
				s.Hosts.Local = nil
			}
			tr.Action = c.action
			switch c.target {
			case here:
				tr.TargetID = d.localTargetID()
			case elsewhere:
				tr.TargetID = "local_of-another-engine"
			default:
				tr.TargetID = hostTargetID(c.target)
			}
			if c.gone {
				testutil.OK(t, s.Stacks.Delete("example"))
			}
			got := run(d, tr, "refused")
			if got.Status != "rejected" || got.Reason != c.want || got.OperationID != "refused" {
				t.Fatalf("%+v, want %s", got, c.want)
			}
			events := journalEvents(t, s)
			if len(events) != 1 || events[0].Type != "operation.rejected" || events[0].Effects != "none" || events[0].Reason != c.want || events[0].Outcome != "unavailable" {
				t.Fatalf("journaled %+v, want %s", events, c.want)
			}
			if host.sent() != 0 {
				t.Fatal("the host was asked")
			}
		})
	}
}
