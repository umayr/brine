package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

func TestRepositoryAddressesMatch(t *testing.T) {
	const want = "forge.example.test/owner/repo"
	for _, address := range []string{
		"https://forge.example.test/Owner/Repo.git", "https://forge.example.test/owner/repo",
		"git@forge.example.test:owner/repo.git", "ssh://git@forge.example.test:2222/owner/repo.git",
	} {
		if got := repository(address); got != want {
			t.Errorf("%s: %q", address, got)
		}
	}
	for _, address := range []string{"", "/srv/repo", "https://forge.example.test/", "https://other.example.test/owner/repo"} {
		if repository(address) == want {
			t.Errorf("%q matched", address)
		}
	}
}

// A forge's signed push starts the stack's Git auto-deploy, once for each
// delivery, and only for its repository and branch.
func TestGitPushTriggerRunsAutoDeploy(t *testing.T) {
	s, d, host, tr := hostAutomationRig(t)
	st := s.store.(*store.FSStore)
	ctx := context.Background()

	// A Git stack with a local repository standing in for the forge.
	origin := filepath.Join(t.TempDir(), "origin")
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=/dev/null", "-c", "user.name=fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("synthetic Git fixture: %v %s", e, out)
		}
	}
	runGit("init", "-b", "main", origin)
	if err := os.WriteFile(filepath.Join(origin, "compose.pkl"), []byte("config { engine = \"docker\" }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("-C", origin, "add", ".")
	runGit("-C", origin, "commit", "-m", "initial")
	if err := st.Delete("example"); err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("example")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(repo), 0700); err != nil {
		t.Fatal(err)
	}
	runGit("clone", origin, repo)
	const address = "https://forge.example.test/owner/repo.git"
	stack, err := st.CreateFromGit("example", &store.GitSource{URL: address, Branch: "main"}, "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("example", "h1"); err != nil {
		t.Fatal(err)
	}
	s.gitDeployer = deploys.NewAutoDeployer(s.deploys, nil)
	tr.Action, tr.StackID = webhooks.ActionGitPush, webhookStackID(stack)
	if d.Validate(ctx, tr) == nil {
		t.Fatal("accepted while auto-deploy is off")
	}
	src := *stack.Git
	src.AutoDeploy = true
	if err := st.UpdateGitSource("example", &src); err != nil {
		t.Fatal(err)
	}
	if err := d.Validate(ctx, tr); err != nil {
		t.Fatal(err)
	}
	saved, secret, err := s.webhooks.SaveTrigger(ctx, tr)
	if err != nil {
		t.Fatal(err)
	}
	daily := saved
	daily.ID, daily.Version, daily.Schedule = "", 0, &webhooks.DailySchedule{At: "03:00", Zone: "UTC"}
	if _, _, err := s.webhooks.SaveTrigger(ctx, daily); err == nil {
		t.Fatal("a push trigger was scheduled")
	}

	body := func(ref, clone string) string {
		return `{"ref":"` + ref + `","repository":{"clone_url":"` + clone + `","ssh_url":"git@forge.example.test:owner/repo.git"}}`
	}
	main := body("refs/heads/main", address)
	send := func(headers map[string]string, payload string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/hooks/"+saved.ID, strings.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		for name, value := range headers {
			r.Header.Set(name, value)
		}
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		return w
	}
	signed := func(event, delivery, payload string) map[string]string {
		return map[string]string{
			"X-GitHub-Event": event, "X-GitHub-Delivery": delivery,
			"X-Hub-Signature-256": "sha256=" + webhooks.PushSignature([]byte(secret), []byte(payload)),
		}
	}
	queued := func() int {
		t.Helper()
		requests, err := s.webhooks.Requests(ctx, saved.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(requests)
	}

	// Refused: no signature, another secret, a changed body, the signed
	// format of other senders, and a form-encoded delivery.
	for name, headers := range map[string]map[string]string{
		"unsigned":     {"X-GitHub-Event": "push", "X-GitHub-Delivery": "a"},
		"wrong secret": {"X-GitHub-Event": "push", "X-GitHub-Delivery": "a", "X-Hub-Signature-256": "sha256=" + webhooks.PushSignature([]byte("other"), []byte(main))},
		"changed body": signed("push", "a", main+" "),
		"brine format": {"Brine-Timestamp": "1", "Brine-Signature": webhooks.Sign([]byte(secret), "1", []byte(main))},
	} {
		if w := send(headers, main); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	form := signed("push", "a", main)
	form["Content-Type"] = "application/x-www-form-urlencoded"
	if w := send(form, main); w.Code != http.StatusUnsupportedMediaType {
		t.Error("form encoded", w.Code)
	}
	for name, tc := range map[string]struct{ event, payload string }{
		"ping":             {"ping", `{"zen":"synthetic"}`},
		"other event":      {"issues", main},
		"other branch":     {"push", body("refs/heads/dev", address)},
		"tag":              {"push", body("refs/tags/main", address)},
		"other repository": {"push", `{"ref":"refs/heads/main","repository":{"clone_url":"https://forge.example.test/owner/else.git"}}`},
	} {
		if w := send(signed(tc.event, "ignored", tc.payload), tc.payload); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if queued() != 0 || host.applies != 0 {
		t.Fatal("something was queued", queued())
	}

	// Gitea's and Forgejo's own header, without the sha256= prefix.
	gitea := map[string]string{"X-Gitea-Event": "push", "X-Gitea-Delivery": "delivery-1", "X-Gitea-Signature": webhooks.PushSignature([]byte(secret), []byte(main))}
	for range 2 {
		if w := send(gitea, main); w.Code != http.StatusAccepted {
			t.Fatal(w.Code, w.Body)
		}
	}
	if queued() != 1 {
		t.Fatal("a repeated delivery was queued again", queued())
	}

	result := d.Execute(ctx, saved, webhooks.IncomingRequest{ID: "req_push", TriggerID: saved.ID})
	if result.Status != "completed" || result.Outcome != "success" || host.applies != 1 {
		t.Fatalf("%+v applies=%d", result, host.applies)
	}
	// The same commit is not sent again.
	result = d.Execute(ctx, saved, webhooks.IncomingRequest{ID: "req_again", TriggerID: saved.ID})
	if result.Status != "rejected" || result.Reason != "commit_already_sent" || host.applies != 1 {
		t.Fatalf("%+v applies=%d", result, host.applies)
	}
	// A commit whose deploy gets no answer is unknown, never success.
	if err := os.WriteFile(filepath.Join(origin, "compose.pkl"), []byte("config { engine = \"docker\" }\n// next\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runGit("-C", origin, "commit", "-am", "next")
	host.outcome = ""
	for range 2 {
		result = settled(t, d, saved, "req_lost", d.Execute(ctx, saved, webhooks.IncomingRequest{ID: "req_lost", TriggerID: saved.ID}))
		if result.Status != "unknown" || result.Outcome != "unknown" || host.applies != 2 {
			t.Fatalf("%+v applies=%d", result, host.applies)
		}
	}

	// A stack that moved is never deployed by the old trigger.
	if err := st.SetHost("example", "h2"); err != nil {
		t.Fatal(err)
	}
	moved := signed("push", "delivery-2", main)
	if w := send(moved, main); w.Code != http.StatusForbidden || queued() != 1 {
		t.Fatal(w.Code, w.Body)
	}
}

// A push refused because the stack already has a queued request is still owed a
// pass.
func TestGitPushRefusedAsBusyIsOwed(t *testing.T) {
	s, d, _, tr := hostAutomationRig(t)
	st := s.store.(*store.FSStore)
	if err := st.Delete("example"); err != nil {
		t.Fatal(err)
	}
	repo, err := st.RepoDir("example")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("config {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	stack, err := st.CreateFromGit("example", &store.GitSource{URL: "https://forge.example.test/owner/repo.git", Branch: "main", AutoDeploy: true}, "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetHost("example", "h1"); err != nil {
		t.Fatal(err)
	}
	passes := make(chan string, 4)
	s.gitDeployer = deploys.NewAutoDeployer(s.deploys, func(_ context.Context, name, _ string) { passes <- name })
	poll := func() bool {
		s.gitDeployer.Poll(t.Context())
		select {
		case <-passes:
			return true
		case <-time.After(5 * time.Second):
			return false
		}
	}
	tr.Action, tr.StackID = webhooks.ActionGitPush, webhookStackID(stack)
	if !poll() {
		t.Fatal("no first pass")
	}
	// The next one is due in minutes, but for the push.
	d.Deferred(t.Context(), tr)
	if !poll() {
		t.Fatal("not owed")
	}
}
