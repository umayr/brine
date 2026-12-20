package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
	"golang.org/x/sys/unix"
)

func retiredServer(t *testing.T) (*Server, *store.FSStore) {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	fs, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return New(cfg, agent.NewLocalAgent(nil, dill.New()), fs, nil, nil, nil), fs
}

func syntheticIntent(stack string) store.ManualDeploymentIntent {
	return store.ManualDeploymentIntent{Host: "edge", Target: strings.Repeat("a", 64), Stack: stack, Mode: "create", Request: strings.Repeat("b", 32), Journal: strings.Repeat("c", 32), Selection: "sha256:" + strings.Repeat("d", 64), Stage: strings.Repeat("e", 32), Manifest: strings.Repeat("f", 64)}
}

func gitStack(t *testing.T, fs *store.FSStore, name string) *store.Stack {
	t.Helper()
	repo, err := fs.RepoDir(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte("config { engine = \"docker\" }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := fs.CreateFromGit(name, &store.GitSource{URL: "https://example.invalid/fixture.git", Branch: "main"}, "compose.pkl")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestStartsWithoutHTTPSHistory(t *testing.T) {
	s, _ := retiredServer(t)
	if requests, err := s.unresolvedHTTPS(); err != nil || requests != nil {
		t.Fatal(requests, err)
	}
}

func TestStartsWhenEveryHTTPSRequestIsResolved(t *testing.T) {
	s, fs := retiredServer(t)
	i := syntheticIntent("web")
	if err := fs.SaveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	if err := fs.ResolveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	requests, err := s.unresolvedHTTPS()
	if err != nil || len(requests) != 1 || !requests[0].Resolved {
		t.Fatal(requests, err)
	}
}

// Brine cannot look up an HTTPS request's outcome any more, so it does not
// start while one has none, and names it so it can be resolved on the last
// release that can.
func TestRefusesToStartWithAnUnresolvedHTTPSRequest(t *testing.T) {
	s, fs := retiredServer(t)
	if err := fs.SaveManualIntent(syntheticIntent("web")); err != nil {
		t.Fatal(err)
	}
	_, err := s.unresolvedHTTPS()
	if err == nil {
		t.Fatal("started with an unresolved HTTPS request")
	}
	for _, want := range []string{"stack web", "target edge", "create request " + strings.Repeat("b", 32), "Brine v0.15.0"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal does not say %q: %v", want, err)
		}
	}
}

func TestRefusesToStartWhenTheHTTPSRecordCannotBeRead(t *testing.T) {
	s, _ := retiredServer(t)
	// Only the ledger, without the files that prove it was written whole.
	if err := os.WriteFile(filepath.Join(s.cfg.DataDir, "manual-deployments.json"), []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.unresolvedHTTPS(); err == nil || !strings.Contains(err.Error(), "cannot be read") || !strings.Contains(err.Error(), "v0.15.0") {
		t.Fatal("an unreadable record was taken for none:", err)
	}
}

func TestRefusesToStartWithAnUnfinishedGitDeployOrSync(t *testing.T) {
	commit := strings.Repeat("1", 40)
	for name, policy := range map[string]store.RemoteGitPolicy{
		"pending": {Enabled: true, Phase: "pending", Commit: commit, Seen: commit, Request: strings.Repeat("2", 32)},
		"sync":    {Phase: "blocked", Reason: "source-sync-unconfirmed", SourceSync: strings.Repeat("3", 32)},
	} {
		t.Run(name, func(t *testing.T) {
			s, fs := retiredServer(t)
			st := gitStack(t, fs, "app")
			source := st.RemoteGitSource()
			policy.Host, policy.Target, policy.Source = "edge", strings.Repeat("a", 64), source
			if err := fs.SwapRemoteGit("app", source, nil, &policy); err != nil {
				t.Fatal(err)
			}
			_, err := s.unresolvedHTTPS()
			if err == nil || !strings.Contains(err.Error(), "stack app on target edge") || !strings.Contains(err.Error(), "v0.15.0") {
				t.Fatal(err)
			}
		})
	}
}

// A registry that cannot be read is reported, never a reason not to start,
// and the file is left as it was.
func TestOldTargetsThatCannotBeReadAreReportedAndKept(t *testing.T) {
	s, _ := retiredServer(t)
	s.cfg.RemoteRegistryDir = t.TempDir()
	path := filepath.Join(s.cfg.RemoteRegistryDir, "targets.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := s.retiredHTTPS(context.Background(), nil)
	if !got.Unreadable || got.Targets != nil {
		t.Fatalf("%+v", got)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "{not json" {
		t.Fatal("the old registry changed", err)
	}
}

func TestOldTargetsAndTheirBindingsAreListed(t *testing.T) {
	s, fs := retiredServer(t)
	s.cfg.RemoteRegistryDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(s.cfg.RemoteRegistryDir, "targets.json"), []byte(`{"version":2,"targets":[{"id":"edge","https_address":"192.0.2.1:9443","https_pairing":"synthetic","revision":1}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st := gitStack(t, fs, "app")
	source := st.RemoteGitSource()
	if err := fs.SwapRemoteGit("app", source, nil, &store.RemoteGitPolicy{Host: "gone", Target: strings.Repeat("a", 64), Source: source, Phase: "disabled"}); err != nil {
		t.Fatal(err)
	}
	got := s.retiredHTTPS(context.Background(), nil)
	if got.Unreadable || len(got.Targets) != 1 || got.Targets[0].ID != "edge" || !got.Targets[0].HTTPS || !got.Bound {
		t.Fatalf("%+v", got)
	}
}

// A trigger bound to an old HTTPS target never runs: it cannot be enabled and
// a call to it is refused with target_retired, sending nothing.
func TestRetiredTargetTriggersAreRefused(t *testing.T) {
	s, fs, _, calls := dispatcherServer(t)
	d := s.webhookDispatcher.(*webhookDispatcher)
	stack, err := fs.Get("example")
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range webhooks.Actions {
		grant := webhooks.Trigger{StackID: webhookStackID(stack), TargetID: "remote_" + strings.Repeat("a", 64), Action: action}
		if err := d.Validate(context.Background(), grant); !errors.Is(err, webhooks.ErrUnsupported) {
			t.Fatalf("%s validated: %v", action, err)
		}
		result := d.Execute(context.Background(), grant, webhooks.IncomingRequest{ID: webhooks.NewOperationID()})
		if result.Status != "rejected" || result.Reason != RetiredTargetReason {
			t.Fatalf("%s ran: %+v", action, result)
		}
	}
	if calls.sent() != 0 {
		t.Fatal("a retired trigger reached a host")
	}
}

// A store that cannot read the record is not taken for one with no requests.
func TestRefusesToStartWithoutTheHTTPSRecord(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s := New(cfg, agent.NewLocalAgent(nil, dill.New()), nil, nil, nil, nil)
	if _, err := s.unresolvedHTTPS(); err == nil || !strings.Contains(err.Error(), "cannot read the record") {
		t.Fatal("started without the record:", err)
	}
}

// Another process holding the data directory, as an older Brine still running
// does, is named as such.
func TestRefusesToStartWhileTheDataDirectoryIsLocked(t *testing.T) {
	s, _ := retiredServer(t)
	dir, err := unix.Open(s.cfg.DataDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(dir)
	// Another open file description, as another process has.
	if err := unix.Flock(dir, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := s.unresolvedHTTPS(); err == nil || !strings.Contains(err.Error(), "locked by another process (an older Brine still running?)") {
		t.Fatal(err)
	}
}
