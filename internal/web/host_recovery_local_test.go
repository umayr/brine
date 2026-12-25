package web

import (
	"context"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// A local Git stack whose entrypoint is missing or leads outside its folder
// stays in the inventory and is recovered through Brine's own agent. Deploy
// refuses before anything is sent, a reviewed stop and down run by the stack's
// labels, and they say so, and a recipe that is repaired deploys again. It is
// the agent path's counterpart of the dill program's recovery contract.
func TestUnreadableLocalStackIsRecoveredByLabelsThroughTheAgent(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	for _, kind := range []string{"missing", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			r, _ := newLocalDeployRig(t)
			r.handler.git = gitpkg.New()
			r.host.actions = []string{"up", "stop", "down"}
			r.host.existing = []*agentapi.Container{{Stack: "g"}}
			// Neither a missing entrypoint nor a link out of the folder is a project
			// Brine can read, so neither is uploaded.
			wantFallback, wantText := hostdeploy.FallbackSource, "could not read"
			repo, err := r.store.RepoDir("g")
			if err != nil {
				t.Fatal(err)
			}
			if err = os.MkdirAll(repo, 0o700); err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(repo, "compose.pkl")
			if err = os.WriteFile(entry, []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			git := func(args ...string) {
				t.Helper()
				c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
				c.Dir = repo
				if out, err := c.CombinedOutput(); err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
			}
			git("init", "-q")
			git("add", ".")
			git("commit", "-q", "-m", "source")
			if _, err = r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, ""); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(t.TempDir(), "outside")
			if err = os.WriteFile(outside, []byte("sensitive-synthetic"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err = os.Remove(entry); err != nil {
				t.Fatal(err)
			}
			if kind == "symlink" {
				if err = os.Symlink(outside, entry); err != nil {
					t.Fatal(err)
				}
			}
			if list, err := r.store.List(); err != nil || len(list) < 1 {
				t.Fatalf("inventory: %v %v", list, err)
			}

			// Deploy refuses before the host is asked anything.
			w := r.post("/web/stacks/g/host/plan", nil)
			body := w.Body.String()
			if strings.Contains(body, "Apply to this host") || r.host.applies != 0 {
				t.Fatalf("up: %d %s", w.Code, body)
			}
			if len(r.host.planReqs) != 0 || r.host.uploads != 0 {
				t.Fatalf("up: the host was asked: %d plans, %d uploads", len(r.host.planReqs), r.host.uploads)
			}
			if kind == "missing" && !strings.Contains(body, "its entrypoint compose.pkl is not among the stack&#39;s files. Nothing was sent.") {
				t.Fatalf("up: %s", body)
			}
			if kind == "symlink" && (!strings.Contains(body, "compose.pkl is a link that is absolute") || len(r.host.planReqs) != 0) {
				t.Fatalf("up: %s (host asked %d times)", body, len(r.host.planReqs))
			}
			if strings.Contains(body, "sensitive-synthetic") || strings.Contains(body, outside) {
				t.Fatalf("the refusal shows where the link points: %s", body)
			}

			// A reviewed stop and down name the labels and send no project.
			for _, action := range []hostdeploy.Action{hostdeploy.ActionStop, hostdeploy.ActionDown} {
				before := r.host.applies
				w = r.post("/web/stacks/g/host/plan", url.Values{"action": {string(action)}})
				body := w.Body.String()
				if w.Code != 200 || !strings.Contains(body, "without the project") || !strings.Contains(body, wantText) || strings.Contains(body, "Not deployed by Brine") {
					t.Fatalf("%s plan: %d %s", action, w.Code, body)
				}
				if req := r.host.planReqs[len(r.host.planReqs)-1].GetRequest(); req.GetRecipe() != nil || req.GetStack() != "g" {
					t.Fatalf("%s sent a project: %+v", action, req)
				}
				id := requestID(t, body)
				w = r.post("/web/stacks/g/host/apply", url.Values{"request": {id}})
				if w.Code != 200 || w.Header().Get("X-Brine-Host-Apply") != "sent" || r.host.applies != before+1 {
					t.Fatalf("%s apply: %d %s", action, w.Code, w.Body.String())
				}
				rec, err := r.svc.Store.Load("g", id)
				if err != nil || rec.Host != hostdeploy.LocalHost || rec.ActionName() != action || rec.Fallback != wantFallback {
					t.Fatalf("%s record: %+v %v", action, rec, err)
				}
				// The host is asked about the finished request before the next.
				r.host.status = &agentapi.RecordAnswer{Answer: &agentapi.RecordAnswer_Result{Result: &agentapi.DeployResult{Outcome: "succeeded"}}}
				r.do("GET", "/web/stacks/g/host/status?request="+id, r.session, nil)
			}

			// Nobody is there to review it, so an unattended trigger sends nothing.
			sent := r.host.applies
			for _, action := range []hostdeploy.Action{hostdeploy.ActionUp, hostdeploy.ActionStop, hostdeploy.ActionDown} {
				if out, err := r.handler.AutomateHostDeploy(context.Background(), "g", "token", action, "", true, nil); err == nil {
					t.Fatalf("unattended %s: %+v", action, out)
				}
			}
			if r.host.applies != sent {
				t.Fatalf("an unattended request was sent: %d, was %d", r.host.applies, sent)
			}

			// Nothing outside the stack was read or changed.
			if got, err := os.ReadFile(outside); err != nil || string(got) != "sensitive-synthetic" {
				t.Fatal("the target outside changed")
			}
			for _, req := range r.host.planReqs {
				if strings.Contains(req.String(), "sensitive-synthetic") {
					t.Fatal("outside bytes reached the host")
				}
			}

			// Repairing the recipe lets it deploy again.
			r.host.unevaluable = false
			if err = os.Remove(entry); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err = os.WriteFile(entry, []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if w = r.post("/web/stacks/g/host/plan", nil); !strings.Contains(w.Body.String(), "Apply to this host") {
				t.Fatalf("repaired: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// A paired host's stack is sent through the same archive, so a link out of its
// folder is refused here too, in the same words, and a stop still runs by
// labels.
func TestUnreadablePairedStackIsRefusedAndStoppedByLabels(t *testing.T) {
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	r := newDeployRig(t)
	r.handler.git = gitpkg.New()
	r.host.actions = []string{"up", "stop", "down"}
	repo, err := r.store.RepoDir("g")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside")
	if err = os.WriteFile(outside, []byte("sensitive-synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(repo, "compose.pkl")
	if err = os.WriteFile(entry, []byte("amends \"dill.pkl\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.email=t@example.invalid", "-c", "user.name=t"}, args...)...)
		c.Dir = repo
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-q", "-m", "source")
	if _, err = r.store.CreateFromGit("g", &store.GitSource{URL: "https://example.invalid/r.git", Branch: "main"}, ""); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, entry); err != nil {
		t.Fatal(err)
	}
	r.store.SetHost("g", "h1")
	w := r.post("/web/stacks/g/host/plan", nil)
	body := w.Body.String()
	if !strings.Contains(body, "compose.pkl is a link that is absolute") || strings.Contains(body, outside) || len(r.host.planReqs) != 0 {
		t.Fatalf("up: %d %s", w.Code, body)
	}
	w = r.post("/web/stacks/g/host/plan", url.Values{"action": {"stop"}})
	if body = w.Body.String(); w.Code != 200 || !strings.Contains(body, "without the project") {
		t.Fatalf("stop: %d %s", w.Code, body)
	}
}

// A workspace stack with a file the upload cannot open, such as a link, is not
// sent without it: deploy refuses, naming the file, and a reviewed stop and down
// run by labels, as for any source that cannot be read.
func TestWorkspaceStackWithAnUnreadableFileIsNotSentWithoutIt(t *testing.T) {
	r, _ := newLocalDeployRig(t)
	r.host.actions = []string{"up", "stop", "down"}
	r.host.existing = []*agentapi.Container{{Stack: "web"}}
	stack, err := r.store.Get("web")
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside-synthetic")
	if err = os.WriteFile(outside, []byte("sensitive-synthetic"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(outside, filepath.Join(filepath.Dir(stack.PklPath), "shared.pkl")); err != nil {
		t.Fatal(err)
	}
	w := r.post("/web/stacks/web/host/plan", nil)
	body := w.Body.String()
	if strings.Contains(body, "Apply to this host") || !strings.Contains(body, "shared.pkl cannot be read") || len(r.host.planReqs) != 0 || strings.Contains(body, "synthetic") {
		t.Fatalf("up: %d %s (host asked %d times)", w.Code, body, len(r.host.planReqs))
	}
	for _, action := range []hostdeploy.Action{hostdeploy.ActionStop, hostdeploy.ActionDown} {
		w = r.post("/web/stacks/web/host/plan", url.Values{"action": {string(action)}})
		body = w.Body.String()
		if w.Code != 200 || !strings.Contains(body, "without the project") {
			t.Fatalf("%s: %d %s", action, w.Code, body)
		}
		if req := r.host.planReqs[len(r.host.planReqs)-1].GetRequest(); req.GetRecipe() != nil {
			t.Fatalf("%s sent a project", action)
		}
	}
}
