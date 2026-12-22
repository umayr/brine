package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/snapshothistory"
)

type Config struct {
	Port                string
	Bind                string // literal listen address
	DataDir             string
	Engine              string // "docker" | "podman"
	EngineSocket        string // Docker-compatible engine host/socket, e.g. unix:///var/run/docker.sock
	StagingSocket       string // opt-in local dill-serve Unix socket
	StagingIdentity     string // operator-asserted stable target identifier
	SecretProviders     string // optional private operator policy of secret provider connections
	SecretsDir          string // where Dill reads secret files on this host
	HostHelperSocket    string // opt-in socket of brine-host-helper, for snapshot blocks
	SourceHistoryDir    string // existing separately initialized private source-revision archive
	SourceHistoryKey    string // pre-existing 32-byte key in a separate private directory
	SourceHistoryLimits snapshothistory.SourceArchiveLimits
	Dev                 bool // hot-reload templates in dev mode
	Console             bool // consoles for this machine's containers

	// AgentsEnabled lets other hosts connect with their own agent. AgentImage is
	// the image they run; empty means the published image of this version.
	AgentsEnabled bool
	AgentImage    string

	// Metrics serves GET /metrics for Prometheus.
	Metrics bool

	// RemoteRegistryDir is where an earlier release kept the HTTPS targets it
	// paired. They are no longer used: Brine reads only their IDs, to list them
	// for re-pairing, and backs the directory up as it is.
	RemoteRegistryDir string

	// Restart-only metrics history settings. These are not write authorization.
	MetricsHistoryEnabled  bool
	MetricsHistoryDir      string
	MetricsHistoryMaxPages int

	WebhooksEnabled           bool
	WebhooksDir               string
	ProcedureSocket           string
	ProcedureRevision         string
	WebhooksKeyFile           string
	WebhooksAllowPrivateCIDRs []string
	WebhooksMaxPending        int
	WebhooksRetention         time.Duration

	// Control-plane snapshots. An empty directory disables them.
	BackupDir      string
	BackupInterval time.Duration // 0: manual only
	BackupKeep     int

	// Audit log. Always on; empty AuditDir means <DataDir>/audit, and a zero
	// AuditMaxBytes means the default size limit.
	AuditDir      string
	AuditMaxBytes int64

	// Authentication. Password/APIToken may be empty, in which case
	// credentials are loaded from {DataDir}/credentials.json or generated.
	AuthUser      string
	AuthPassword  string
	APIToken      string
	NoAuth        bool
	SecureCookies bool

	SessionTTL     time.Duration
	RequestTimeout time.Duration // ordinary HTTP handlers
	DeployTimeout  time.Duration // dill/git commands
}

func Default() *Config {
	home, _ := os.UserHomeDir()
	return &Config{
		Port:    "8080",
		Bind:    "127.0.0.1",
		DataDir: filepath.Join(home, ".brine"),
		Engine:  "docker",

		AuthUser:     os.Getenv("BRINE_AUTH_USER"),
		AuthPassword: os.Getenv("BRINE_AUTH_PASSWORD"),
		APIToken:     os.Getenv("BRINE_API_TOKEN"),

		SessionTTL:     12 * time.Hour,
		RequestTimeout: 30 * time.Second,
		DeployTimeout:  30 * time.Minute,
		SecretsDir:     "/run/dill/secrets",
	}
}

// imageReference allows only characters that need no quoting in a shell,
// because the image becomes part of a command that the owner runs.
var imageReference = regexp.MustCompile(`^([a-z0-9][A-Za-z0-9._:/@-]*)?$`)

// Validate rejects ambiguous binds and prevents unauthenticated non-loopback serving.
func (c *Config) Validate() error {
	if !audit.ValidateMax(c.AuditMaxBytes) {
		return fmt.Errorf("audit log limit must be %d KiB to %d MiB", audit.MinMaxBytes>>10, audit.MaxMaxBytes>>20)
	}
	if c.AuditDir != "" && (!filepath.IsAbs(c.AuditDir) || filepath.Clean(c.AuditDir) != c.AuditDir || strings.ContainsAny(c.AuditDir, "\x00\r\n")) {
		return fmt.Errorf("audit directory must be a clean absolute path")
	}
	if c.AgentsEnabled && c.NoAuth {
		return fmt.Errorf("connecting other hosts requires authentication")
	}
	if c.Metrics && c.NoAuth {
		return fmt.Errorf("--metrics requires authentication")
	}
	if !imageReference.MatchString(c.AgentImage) {
		return fmt.Errorf("agent image must be an image reference such as ghcr.io/umayr/brine:v1.2.3")
	}
	if c.Console && (c.NoAuth || c.Dev) {
		return fmt.Errorf("--console requires authentication and no dev mode")
	}
	if err := c.validateWebhooks(); err != nil {
		return err
	}
	if err := c.validateBackup(); err != nil {
		return err
	}
	if _, err := c.MetricsHistoryFolder(); err != nil {
		return err
	}
	if c.SecretsDir != "" && (!filepath.IsAbs(c.SecretsDir) || filepath.Clean(c.SecretsDir) != c.SecretsDir || c.SecretsDir == "/" || strings.ContainsAny(c.SecretsDir, "\x00\r\n")) {
		return fmt.Errorf("secrets directory must be a clean absolute path")
	}
	if c.HostHelperSocket != "" && !filepath.IsAbs(c.HostHelperSocket) {
		return fmt.Errorf("host helper socket must be an absolute path")
	}
	if c.SecretProviders != "" && (c.NoAuth || !filepath.IsAbs(c.SecretProviders) || filepath.Clean(c.SecretProviders) != c.SecretProviders) {
		return fmt.Errorf("secret providers require authentication and an absolute private operator policy")
	}
	validAbsPath := func(p string) bool {
		return filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" && !strings.ContainsAny(p, "\x00\r\n")
	}
	if c.SourceHistoryDir != "" || c.SourceHistoryKey != "" {
		if !validAbsPath(c.SourceHistoryDir) || !validAbsPath(c.SourceHistoryKey) || c.NoAuth || c.StagingSocket != "" {
			return fmt.Errorf("source history requires explicit archive and key paths, authentication and a local-only manager without staging")
		}
	}
	if l := c.SourceHistoryLimits; l != (snapshothistory.SourceArchiveLimits{}) {
		if c.SourceHistoryDir == "" {
			return fmt.Errorf("source history limits require explicit archive and key paths")
		}
		if _, err := l.Resolve(); err != nil {
			return fmt.Errorf("source history limits: objects must be 1–%d and bytes 1–%d (0 uses the default)", snapshothistory.MaxSourceArchiveObjects, snapshothistory.MaxSourceArchiveBytes)
		}
	}
	if c.RemoteRegistryDir != "" && !validAbsPath(c.RemoteRegistryDir) {
		return fmt.Errorf("the old HTTPS targets directory must be a clean absolute path")
	}
	if c.StagingSocket != "" || c.StagingIdentity != "" {
		if c.NoAuth || !filepath.IsAbs(c.StagingSocket) || filepath.Clean(c.StagingSocket) != c.StagingSocket || strings.IndexByte(c.StagingSocket, 0) >= 0 || !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$`).MatchString(c.StagingIdentity) {
			return fmt.Errorf("local staging requires authentication, an absolute clean Unix socket and a stable target identifier")
		}
	}
	ip := net.ParseIP(c.Bind)
	if ip == nil {
		return fmt.Errorf("bind must be a literal IP address")
	}
	if c.NoAuth && !ip.IsLoopback() {
		return fmt.Errorf("--no-auth requires a loopback bind")
	}
	return nil
}

// EffectiveAuditDir is where the audit log lives.
func (c *Config) EffectiveAuditDir() string {
	if c.AuditDir != "" {
		return c.AuditDir
	}
	return filepath.Join(c.DataDir, "audit")
}
