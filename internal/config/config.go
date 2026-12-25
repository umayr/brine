package config

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/snapshothistory"
)

// StateAdvice is what to do about a file of Brine's state that cannot be used.
const StateAdvice = "After going back to an older Brine, start the newer one again, or put back the copy of the data folder made before the upgrade. Otherwise restore the file from a backup. See https://github.com/umayr/brine/blob/main/docs/upgrading.md"

type Config struct {
	Port                string
	Bind                string // literal listen address
	DataDir             string
	Engine              string // "docker" | "podman"
	EngineSocket        string // Docker-compatible engine host/socket, e.g. unix:///var/run/docker.sock
	SecretProviders     string // optional private operator policy of secret provider connections
	SecretsDir          string // where Dill reads secret files on this host
	SourceHistoryDir    string // existing separately initialized private source-revision archive
	SourceHistoryKey    string // pre-existing 32-byte key in a separate private directory
	SourceHistoryLimits snapshothistory.SourceArchiveLimits
	Dev                 bool // hot-reload templates in dev mode
	Console             bool // consoles for this machine's containers

	// AgentImage is the image that paired hosts run their agent from; empty means
	// the published image of this version.
	AgentImage string

	// Metrics serves GET /metrics for Prometheus.
	Metrics bool

	// Restart-only metrics history settings. These are not write authorization.
	MetricsHistoryEnabled  bool
	MetricsHistoryDir      string
	MetricsHistoryMaxPages int

	WebhooksEnabled           bool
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

	// Authentication. Password/APIToken may be empty, in which case their
	// hashes are loaded from {DataDir}/credentials.json or generated.
	AuthUser      string
	AuthPassword  string
	APIToken      string
	NoAuth        bool
	SecureCookies bool
	// TrustedProxies are the proxies in front of Brine whose X-Forwarded-For
	// says who sent a request.
	TrustedProxies []netip.Prefix

	// Sign-in through an OpenID Connect provider; all empty means none.
	OIDC auth.OIDCConfig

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
		SecretsDir:     "/var/lib/dill/secrets",
	}
}

// imageReference allows only characters that need no quoting in a shell,
// because the image becomes part of a command that the owner runs.
var imageReference = regexp.MustCompile(`^([a-z0-9][A-Za-z0-9._:/@-]*)?$`)

// examplePassword is what packaging/brine.env.example held, which anyone can read.
const examplePassword = "CHANGE_ME"

// Validate rejects ambiguous binds and prevents unauthenticated non-loopback serving.
func (c *Config) Validate() error {
	if !audit.ValidateMax(c.AuditMaxBytes) {
		return fmt.Errorf("audit log limit must be %d KiB to %d MiB", audit.MinMaxBytes>>10, audit.MaxMaxBytes>>20)
	}
	if c.AuditDir != "" && (!filepath.IsAbs(c.AuditDir) || filepath.Clean(c.AuditDir) != c.AuditDir || strings.ContainsAny(c.AuditDir, "\x00\r\n")) {
		return fmt.Errorf("audit directory must be a clean absolute path")
	}
	if c.AuthPassword == examplePassword || c.APIToken == examplePassword {
		return fmt.Errorf("the password or API token is still %s, from the example file: set your own, or remove the line and Brine makes one", examplePassword)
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
	if c.SecretProviders != "" && (c.NoAuth || !filepath.IsAbs(c.SecretProviders) || filepath.Clean(c.SecretProviders) != c.SecretProviders) {
		return fmt.Errorf("secret providers require authentication and an absolute private operator policy")
	}
	validAbsPath := func(p string) bool {
		return filepath.IsAbs(p) && filepath.Clean(p) == p && p != "/" && !strings.ContainsAny(p, "\x00\r\n")
	}
	if c.SourceHistoryDir != "" || c.SourceHistoryKey != "" {
		if !validAbsPath(c.SourceHistoryDir) || !validAbsPath(c.SourceHistoryKey) || c.NoAuth {
			return fmt.Errorf("source history requires explicit archive and key paths and authentication")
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
