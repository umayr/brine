package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/store"
)

func agentsServer(t *testing.T, cfg *config.Config) (*Server, *hosts.Manager) {
	t.Helper()
	authn, err := auth.New(auth.Config{User: "owner", Password: "synthetic-password", APIToken: "synthetic-token"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	recipes, err := store.NewFSRecipeStore(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	s := New(cfg, agent.NewLocalAgent(nil, dill.New()), st, recipes, git.New(), authn)
	paired := openPaired(t, filepath.Join(cfg.DataDir, "hosts"))
	s.AcceptAgents(paired)
	return s, paired
}

func openPaired(t *testing.T, dir string) *hosts.Manager {
	t.Helper()
	paired, err := hosts.Open(dir, "example/brine:test", t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paired.Close)
	return paired
}

// pair runs an agent that can only read against the Brine at url until the test ends.
func pair(t *testing.T, paired *hosts.Manager, url, dir string) {
	t.Helper()
	pairAs(t, paired, url, dir, agentapi.Access_ACCESS_READ_ONLY, &agenthost.Service{Version: "test"})
}

func pairAs(t *testing.T, paired *hosts.Manager, url, dir string, access agentapi.Access, service *agenthost.Service) {
	t.Helper()
	code := ""
	if len(paired.List()) == 0 {
		join, err := paired.CreateJoin(t.Context(), hosts.JoinRequest{
			Name: "nas", Access: access, Engine: agentapi.EngineKind_ENGINE_KIND_DOCKER, BrineURL: url,
		})
		if err != nil {
			t.Fatal(err)
		}
		code, _, _ = strings.Cut(strings.TrimPrefix(join.Command, agentlink.JoinVariable+"="), " ")
	}
	a, err := agentlink.OpenAgent(dir, code, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	service.Access = a.Access
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() { defer close(ended); _ = a.Run(ctx, service) }()
	t.Cleanup(func() { cancel(); <-ended })
}

func waitDescribed(t *testing.T, paired *hosts.Manager) hosts.Host {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if list := paired.List(); len(list) == 1 && list[0].Connected && list[0].Description != nil {
			return list[0]
		}
	}
	t.Fatal("the host did not connect")
	return hosts.Host{}
}

// An agent has no account, so its one route is open. Nothing else may be.
func TestAgentsConnectWithoutSigningIn(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	s, paired := agentsServer(t, cfg)
	ts := httptest.NewServer(s.router)
	defer ts.Close()

	pair(t, paired, ts.URL, t.TempDir())
	if host := waitDescribed(t, paired); host.Description.AgentVersion != "test" || host.Description.Access != agentapi.Access_ACCESS_READ_ONLY {
		t.Errorf("description: %v", host.Description)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, request := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, agentlink.Path, http.StatusUpgradeRequired}, // reached, but not a WebSocket
		{http.MethodPost, agentlink.Path, http.StatusFound},
		{http.MethodGet, agentlink.Path + "/", http.StatusFound},
		{http.MethodGet, "/agent", http.StatusFound},
		{http.MethodGet, "/agent/connect/../../stacks", http.StatusFound},
		{http.MethodGet, "/stacks", http.StatusFound},
	} {
		r, err := http.NewRequest(request.method, ts.URL+request.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		signIn := response.StatusCode == http.StatusFound && strings.HasPrefix(response.Header.Get("Location"), "/login")
		refused := response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden
		if request.want == http.StatusFound && !signIn && !refused || request.want != http.StatusFound && response.StatusCode != request.want {
			t.Errorf("%s %s: %d %s", request.method, request.path, response.StatusCode, response.Header.Get("Location"))
		}
	}
}

// Losing the hosts folder means pairing every host again, so a restored backup
// must be enough for them to come back by themselves.
func TestBackupKeepsHostsPaired(t *testing.T) {
	root := backupTestRoot(t)
	cfg := config.Default()
	cfg.DataDir = filepath.Join(root, "data")
	s, paired := agentsServer(t, cfg)
	var current atomic.Pointer[http.Handler]
	current.Store(&s.router)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { (*current.Load()).ServeHTTP(w, r) }))
	defer ts.Close()
	agentDir := t.TempDir()
	pair(t, paired, ts.URL, agentDir)
	before := waitDescribed(t, paired)

	source := s.backupSource()
	source.Lock = nil
	backups := filepath.Join(root, "backups")
	snapshot, err := backup.Take(t.Context(), backups, source)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "restored")
	if _, err := backup.Restore(filepath.Join(backups, snapshot), target); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(target, "*", "hosts"))
	if err != nil || len(found) != 1 {
		t.Fatalf("restored hosts folders: %v %v", found, err)
	}
	paired.Close()
	restored := openPaired(t, found[0])
	var handler http.Handler = restored
	current.Store(&handler)
	if after := waitDescribed(t, restored); after.ID != before.ID || after.Name != "nas" {
		t.Errorf("before %+v, after %+v", before, after)
	}
}
