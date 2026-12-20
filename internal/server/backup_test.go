package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/legacybroker"
	"github.com/umayr/brine/internal/legacybroker/legacytest"
	"github.com/umayr/brine/internal/secretbroker"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/webhooks"
)

const backupSentinel = "synthetic-secret-sentinel-7f3a"

// Credential loaders reject sticky temporary ancestors, so fixtures use HOME.
func backupTestRoot(t *testing.T) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.MkdirTemp(home, ".brine-backup-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

func TestBackupSnapshotAndRestoreDrill(t *testing.T) {
	var logged bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logged)
	defer log.SetOutput(previous)

	root := backupTestRoot(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	private := func(name string) string {
		path := filepath.Join(root, name)
		must(os.Mkdir(path, 0700))
		return path
	}
	cfg := config.Default()
	cfg.DataDir = private("data")
	cfg.BackupDir = filepath.Join(root, "backups")
	cfg.BackupKeep = 2
	keyFile := filepath.Join(private("keys"), "webhooks.key")
	key := bytes.Repeat([]byte("K"), 32)
	must(os.WriteFile(keyFile, key, 0600))
	cfg.WebhooksEnabled, cfg.WebhooksDir, cfg.WebhooksKeyFile = true, filepath.Join(cfg.DataDir, "webhooks"), keyFile
	cfg.RemoteRegistryDir = private("registry")

	authn, _, _, err := auth.NewWithCredentials(auth.Config{User: "owner", Password: backupSentinel, APIToken: "token-" + backupSentinel}, cfg.DataDir)
	must(err)
	// Explicit flags persist nothing, so write the documents a running install has.
	must(os.WriteFile(filepath.Join(cfg.DataDir, "credentials.json"), []byte(`{"user":"owner","password":"`+backupSentinel+`","api_token":"token-`+backupSentinel+`"}`), 0600))
	invite := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	must(os.WriteFile(filepath.Join(cfg.DataDir, "members.json"), []byte(`{"version":1,"members":[{"id":"abcdefghijklmnopqrstuv","login":"casey","role":"admin","stacks":[],"invite_hash":"`+invite+`","invite_expiry":"2099-01-01T00:00:00Z"}]}`), 0600))

	st, err := store.NewFSStore(cfg.DataDir)
	must(err)
	_, err = st.Create("alpha", `// `+backupSentinel)
	must(err)
	_, err = st.Create("beta", `config {}`)
	must(err)
	_, err = store.NewFSRecipeStore(cfg.DataDir)
	must(err)

	// A request that was sent and has no final answer must survive the backup.
	hostRecords := hostdeploy.NewStore(filepath.Join(cfg.DataDir, "host-deploys"))
	must(hostRecords.Save(&hostdeploy.Record{RequestID: strings.Repeat("a", 32), Stack: "alpha", Host: "h1", CreatedAt: time.Now(), State: hostdeploy.StateSending}))

	// The old HTTPS targets are backed up as files and listed by ID; the
	// synthetic pairing is never decoded.
	must(os.WriteFile(filepath.Join(cfg.RemoteRegistryDir, "targets.json"), []byte(`{"version":2,"targets":[{"id":"example","https_address":"192.0.2.1:9443","https_pairing":"synthetic","revision":1}]}`), 0o600))

	must(InitializeWebhooks(cfg))
	legacytest.Seed(t, cfg.DataDir, secretbroker.Scope{RegistrationID: strings.Repeat("b", 32), StackName: "alpha", TargetRegistration: "local"}, nil)
	broker, err := legacybroker.OpenState(cfg.DataDir, nil)
	must(err)
	defer broker.Close()

	s := New(cfg, agent.NewLocalAgent(nil, dill.New()), st, nil, nil, authn)
	s.webhooks, err = webhooks.OpenExisting(webhooks.Config{Directory: cfg.WebhooksDir, EncryptionKey: bytes.Clone(key)})
	must(err)
	defer s.webhooks.Close()
	ctx := context.Background()
	trigger, _, err := s.webhooks.SaveTrigger(ctx, webhooks.Trigger{Name: "fixture", StackID: "fixture-stack", TargetID: "fixture-target", Action: "plan", Enabled: true})
	must(err)

	defer s.startBackups(ctx, broker)()
	call := func(method, token string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/backup", nil)
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		s.router.ServeHTTP(response, request)
		return response
	}
	if got := call(http.MethodPost, ""); got.Code == http.StatusOK {
		t.Fatalf("unauthenticated trigger: %d", got.Code)
	}
	response := call(http.MethodPost, "token-"+backupSentinel)
	var outcome backup.Record
	must(json.Unmarshal(response.Body.Bytes(), &outcome))
	if response.Code != http.StatusOK || outcome.Result != backup.Succeeded {
		t.Fatalf("backup: %d %s", response.Code, response.Body)
	}
	history := call(http.MethodGet, "token-"+backupSentinel)
	if history.Code != http.StatusOK || !strings.Contains(history.Body.String(), outcome.Snapshot) {
		t.Fatalf("history: %d %s", history.Code, history.Body)
	}

	snapshot := filepath.Join(cfg.BackupDir, outcome.Snapshot)
	// No key bytes, and nothing readable by others.
	must(filepath.WalkDir(cfg.BackupDir, func(path string, d fs.DirEntry, err error) error {
		must(err)
		info, err := d.Info()
		must(err)
		if info.Mode().Perm()&0077 != 0 {
			t.Errorf("not owner-only: %s %v", path, info.Mode())
		}
		if !d.IsDir() {
			data, err := os.ReadFile(path)
			must(err)
			if bytes.Contains(data, key) {
				t.Errorf("key bytes captured in %s", path)
			}
		}
		return nil
	}))
	// Changes after the snapshot must not appear in the drill.
	_, err = st.Create("gamma", `config {}`)
	must(err)

	var report bytes.Buffer
	target := filepath.Join(root, "drill")
	if err := backup.Drill(ctx, snapshot, target, backup.Keys{Webhooks: keyFile}, &report); err != nil {
		t.Fatalf("drill: %v\n%s", err, &report)
	}
	for _, want := range []string{
		"stacks: matched 2 [alpha (workspace) beta (workspace)]",
		"accounts: matched 2 [admin casey owner owner]",
		"targets: matched 1 [example]",
		"webhook triggers: matched 1 [" + trigger.ID + "]",
		"webhook endpoints: matched 0",
		"retired secret broker: matched 1",
		"host deploy requests: matched 1 [alpha=1 (1 unresolved)]",
		"provision separately: webhook encryption key",
	} {
		if !strings.Contains(report.String(), want) {
			t.Errorf("report lacks %q:\n%s", want, &report)
		}
	}
	manifest, err := os.ReadFile(filepath.Join(snapshot, "manifest.json"))
	must(err)
	recorded, err := os.ReadFile(filepath.Join(cfg.BackupDir, "history.json"))
	must(err)
	for name, text := range map[string]string{"manifest": string(manifest), "history": string(recorded), "log": logged.String(), "report": report.String(), "response": response.Body.String() + history.Body.String()} {
		if strings.Contains(text, backupSentinel) {
			t.Errorf("secret sentinel in %s", name)
		}
	}

	restored, err := hostdeploy.NewStore(filepath.Join(target, "data", "host-deploys")).Unresolved("alpha")
	if err != nil || restored == nil || restored.State != hostdeploy.StateSending {
		t.Fatalf("restored host deploy state: %v %v", restored, err)
	}

	// A drill without the key must fail rather than report a match.
	if err := backup.Drill(ctx, snapshot, filepath.Join(root, "keyless"), backup.Keys{}, &bytes.Buffer{}); err == nil {
		t.Error("drill without the webhook key succeeded")
	}
}
