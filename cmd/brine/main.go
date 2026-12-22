package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/recoverymail"
	"github.com/umayr/brine/internal/secretbindings"
	"github.com/umayr/brine/internal/server"
	"github.com/umayr/brine/internal/snapshothistory"
	"github.com/umayr/brine/internal/store"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		var status exitStatus
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
		fmt.Fprintf(os.Stderr, "error: %s\n", err)
		os.Exit(1)
	}
}

func normalizeDataDir(cfg *config.Config) error {
	abs, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("invalid data directory")
	}
	cfg.DataDir = abs
	return nil
}

func effectiveEngineHost(cfg *config.Config) string {
	host := cfg.EngineSocket
	if host == "" {
		host = engine.DefaultHost(cfg.Engine)
	}
	if filepath.IsAbs(host) {
		host = "unix://" + host
	}
	return host
}

func run() error {
	if len(os.Args) > 1 && os.Args[1] == "agent" {
		return runAgent(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		// The image's HEALTHCHECK: asks the running Brine where it said it
		// listens, whatever --port and --bind it was given.
		return server.Healthcheck(context.Background(), 4*time.Second)
	}
	if err := rejectRetiredFlags(os.Args[1:]); err != nil {
		return err
	}
	pkl.UseVersion(version)
	cfg := config.Default()

	flag.StringVar(&cfg.Port, "port", cfg.Port, "HTTP listen port")
	flag.StringVar(&cfg.Bind, "bind", cfg.Bind, "HTTP listen IP (default loopback)")
	flag.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "directory for storing stack configs")
	flag.StringVar(&cfg.Engine, "engine", cfg.Engine, "container engine: docker or podman")
	flag.StringVar(&cfg.EngineSocket, "engine-socket", cfg.EngineSocket, "container engine socket/host, e.g. unix:///var/run/docker.sock")
	flag.BoolVar(&cfg.Console, "console", false, "let the owner open a shell in this machine's containers. Needs HTTPS (--secure-cookies) or a loopback address")
	retiredAttempts := flag.String("local-attempt-history-dir", "", "ignored and will be removed: every local deploy is a deploy record")
	retiredInitAttempts := flag.Bool("init-local-attempt-history", false, "removed with local attempt history")
	retiredDill := flag.String("dill", "", "ignored and will be removed: stacks on this machine deploy through Brine's own agent")
	flag.StringVar(&cfg.StagingSocket, "staging-socket", "", "opt-in local dill-serve Unix socket")
	flag.StringVar(&cfg.StagingIdentity, "staging-identity", "", "stable operator-asserted staging target identifier")
	flag.StringVar(&cfg.SecretProviders, "secret-providers", "", "absolute private operator policy of secret provider connections (Vault KV v2, Infisical, allowlisted files)")
	retiredPolicy := flag.String("broker-policy", "", "removed: renamed to --secret-providers")
	flag.StringVar(&cfg.SecretsDir, "secrets-dir", cfg.SecretsDir, "directory on this host where Dill reads secret files")
	flag.IntVar(&keepImages, "keep-images", keepImages, keepImagesUsage)
	flag.StringVar(&cfg.HostHelperSocket, "host-helper-socket", "", "absolute path of brine-host-helper's socket, for snapshot blocks of stacks on this machine (default: none is run)")
	retiredInit := flag.Bool("init-broker-state", false, "removed: the secret broker no longer exists")
	flag.BoolVar(&cfg.Dev, "dev", false, "dev mode: serve templates and static files from the repository (run from repo root)")
	flag.BoolVar(&cfg.AgentsEnabled, "agents-enabled", false, "let other hosts connect to this Brine with their own agent")
	flag.BoolVar(&cfg.Metrics, "metrics", false, "serve GET /metrics for Prometheus, to a scoped API key with metrics:read")
	flag.StringVar(&cfg.AgentImage, "agent-image", "", "Brine image that other hosts run as their agent (default: this version's published image)")
	flag.StringVar(&cfg.RemoteRegistryDir, "remote-registry-dir", "", "directory of the HTTPS targets an earlier release paired: read only to list them for re-pairing with Brine's agent")
	retiredHTTPS := registerRetiredHTTPSFlags(flag.CommandLine)
	flag.StringVar(&cfg.SourceHistoryDir, "source-history-dir", "", "pre-initialized private source-revision archive outside Brine data (opt-in)")
	flag.StringVar(&cfg.SourceHistoryKey, "source-history-key", "", "separately provisioned private 32-byte source archive key file")
	flag.IntVar(&cfg.SourceHistoryLimits.Objects, "source-history-max-objects", 0, fmt.Sprintf("maximum source archive objects across all stacks (0: %d, maximum %d)", snapshothistory.DefaultSourceArchiveObjects, snapshothistory.MaxSourceArchiveObjects))
	flag.Int64Var(&cfg.SourceHistoryLimits.Bytes, "source-history-max-bytes", 0, fmt.Sprintf("maximum logical sealed source archive bytes (0: %d MiB, maximum %d MiB)", snapshothistory.DefaultSourceArchiveBytes>>20, snapshothistory.MaxSourceArchiveBytes>>20))
	initSourceHistory := flag.Bool("init-source-history", false, "initialize an empty, externally provisioned source archive and exit; never generate keys")
	registerMetricsHistoryFlags(flag.CommandLine, cfg)
	initWebhooks := flag.Bool("init-webhooks", false, "initialize new webhook state using a pre-provisioned external key, then exit; never repair missing state")
	flag.BoolVar(&cfg.WebhooksEnabled, "webhooks-enabled", false, "enable authenticated webhook management and signed event delivery")
	flag.StringVar(&cfg.ProcedureSocket, "procedure-socket", "", "private local socket for one scheduled Procedure grant")
	flag.StringVar(&cfg.ProcedureRevision, "procedure-revision", "", "operator-approved SHA-256 for the scheduled Procedure")
	flag.StringVar(&cfg.WebhooksDir, "webhooks-dir", "", "absolute private directory for durable webhook state")
	flag.StringVar(&cfg.WebhooksKeyFile, "webhooks-key-file", "", "separately provisioned private file containing exactly 32 raw key bytes, outside Brine data")
	flag.IntVar(&cfg.WebhooksMaxPending, "webhooks-max-pending", 0, "maximum pending webhook deliveries (0: 10000, maximum 100000)")
	flag.DurationVar(&cfg.WebhooksRetention, "webhooks-retention", 0, "webhook event/delivery retention (0: 168h; range 24h–2160h)")
	flag.Func("webhooks-allow-private-cidr", "explicit private receiver subnet; repeatable; metadata, loopback and link-local remain forbidden", func(value string) error {
		cfg.WebhooksAllowPrivateCIDRs = append(cfg.WebhooksAllowPrivateCIDRs, value)
		return nil
	})

	flag.StringVar(&cfg.AuthUser, "auth-user", cfg.AuthUser, "admin username (default: stored or admin)")
	flag.StringVar(&cfg.AuthPassword, "auth-password", cfg.AuthPassword, "admin password (default: generated and persisted)")
	flag.StringVar(&cfg.APIToken, "api-token", cfg.APIToken, "bearer token for API clients (default: generated and persisted)")
	flag.BoolVar(&cfg.NoAuth, "no-auth", false, "disable authentication (local development only)")
	flag.BoolVar(&cfg.SecureCookies, "secure-cookies", false, "mark session cookies Secure (enable when serving over TLS)")
	flag.DurationVar(&cfg.SessionTTL, "session-ttl", cfg.SessionTTL, "login session lifetime")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", cfg.RequestTimeout, "timeout for ordinary HTTP handlers")
	flag.DurationVar(&cfg.DeployTimeout, "deploy-timeout", cfg.DeployTimeout, "timeout for deploy/teardown/git commands")

	flag.StringVar(&cfg.AuditDir, "audit-dir", "", "absolute directory for the audit log (default: <data-dir>/audit)")
	flag.Int64Var(&cfg.AuditMaxBytes, "audit-max-bytes", 0, "audit log size limit in bytes (0: 4 MiB; 64 KiB to 32 MiB); recording stops at the limit, nothing is deleted")
	flag.StringVar(&cfg.BackupDir, "backup-dir", "", "opt-in absolute private directory for snapshots of Brine's own state")
	flag.DurationVar(&cfg.BackupInterval, "backup-interval", 0, "scheduled snapshot interval, at least 1m (0: manual only)")
	flag.IntVar(&cfg.BackupKeep, "backup-keep", 0, "verified snapshots to retain; required with --backup-dir")
	restoreDrill := flag.String("restore-drill", "", "restore this snapshot into --restore-drill-dir, load it, report what matched and exit")
	restoreDrillDir := flag.String("restore-drill-dir", "", "new or empty private directory for --restore-drill")

	quarantineAction := registerQuarantineFlags(flag.CommandLine, &cfg.DataDir, os.Stdout, func(dir string) (io.Closer, error) { return lockInstance(dir, false) })
	localInventoryFlag := flag.Bool("local-agent-inventory", false, "read-only: list what would be refused or behave differently once local stacks use Brine's own agent, then exit")
	ver := flag.Bool("version", false, "print version and exit")
	printSchema := flag.Bool("print-schema", false, "print the Dill schema that new stacks amend and exit")
	resetPassword := flag.Bool("reset-owner-password", false, "offline: replace only the existing file-backed owner password from redirected stdin, then exit")
	flag.Parse()

	if keepImages < 0 {
		return fmt.Errorf("--keep-images must be 0 or more")
	}
	if err := retiredHTTPS.check(); err != nil {
		return err
	}
	if *retiredDill != "" {
		log.Printf("--dill is ignored and will be removed: stacks on this machine deploy through Brine's own agent, which uses the Dill library built into Brine")
	}
	if *retiredInitAttempts {
		return fmt.Errorf("--init-local-attempt-history was removed: every local deploy is a deploy record, so there is no history directory to provision")
	}
	if *retiredAttempts != "" {
		log.Printf("--local-attempt-history-dir is ignored and will be removed: every local deploy is a deploy record, shown in the stack's History; the directory is not read")
	}
	if *retiredPolicy != "" {
		return fmt.Errorf("--broker-policy was renamed to --secret-providers; the secret broker has been removed, so only the providers in that file are used")
	}
	if *retiredInit {
		return fmt.Errorf("--init-broker-state was removed with the secret broker")
	}

	if *resetPassword {
		return resetOwnerPassword(flag.CommandLine, cfg.DataDir, cfg.AuthPassword, os.Stdin)
	}
	if *ver {
		fmt.Println(version)
		return nil
	}
	if *printSchema {
		fmt.Println(pkl.SchemaURI)
		return nil
	}

	if *restoreDrill != "" || *restoreDrillDir != "" {
		if *restoreDrill == "" || *restoreDrillDir == "" {
			return fmt.Errorf("--restore-drill and --restore-drill-dir are required together")
		}
		target, err := filepath.Abs(*restoreDrillDir)
		if err != nil {
			return fmt.Errorf("invalid restore drill directory")
		}
		keys := backup.Keys{Webhooks: cfg.WebhooksKeyFile, SourceHistory: cfg.SourceHistoryKey}
		return backup.Drill(context.Background(), *restoreDrill, target, keys, os.Stdout)
	}

	if *initWebhooks {
		if err := normalizeDataDir(cfg); err != nil {
			return err
		}
		instance, err := lockInstance(cfg.DataDir, true)
		if err != nil {
			return err
		}
		defer instance.Close()
		return server.InitializeWebhooks(cfg)
	}
	if *initSourceHistory {
		if err := normalizeDataDir(cfg); err != nil {
			return err
		}
		if cfg.SourceHistoryDir == "" || cfg.SourceHistoryKey == "" {
			return fmt.Errorf("explicit source archive and key required")
		}
		if err := cfg.Validate(); err != nil {
			return err
		}
		instance, err := lockInstance(cfg.DataDir, true)
		if err != nil {
			return err
		}
		defer instance.Close()
		return snapshothistory.InitializeSourceArchive(cfg.SourceHistoryDir, cfg.SourceHistoryKey, cfg.DataDir)
	}
	if handled, err := quarantineAction(); handled {
		return err
	}
	if *localInventoryFlag {
		return runLocalAgentInventory(cfg, os.Stdout)
	}

	var emptyOption bool
	flag.Visit(func(f *flag.Flag) {
		if (strings.HasPrefix(f.Name, "staging-")) && f.Value.String() == "" {
			emptyOption = true
		}
	})
	if emptyOption {
		return fmt.Errorf("staging options must not be explicitly empty")
	}
	if err := normalizeDataDir(cfg); err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	// Before anything reads or changes the data folder: one Brine per folder.
	instance, err := lockInstance(cfg.DataDir, true)
	if err != nil {
		return err
	}
	defer instance.Close()
	log.Printf("warning: container engine socket access can grant host-level privileges; use an isolated target")

	authn, err := buildAuth(cfg)
	if err != nil {
		return err
	}

	// Initialise stack store.
	st, err := store.NewFSStore(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("init store: %w", err)
	}

	// Initialise recipe store.
	rs, err := store.NewFSRecipeStore(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("init recipe store: %w", err)
	}

	// Initialise container engine.
	var docker *engine.DockerEngine
	effectiveHost := effectiveEngineHost(cfg)
	switch cfg.Engine {
	case "docker", "podman":
		host := effectiveHost
		docker, err = engine.NewDockerEngineWithHost(host)
		if err != nil {
			return fmt.Errorf("init %s engine (%s): %w", cfg.Engine, host, err)
		}
	default:
		return fmt.Errorf("unsupported engine %q (supported: docker, podman)", cfg.Engine)
	}
	defer docker.Close()
	var eng engine.Engine = docker

	// Initialise dill runner.
	runner := dill.New()
	runner.Engine = cfg.Engine
	runner.Socket = strings.TrimPrefix(effectiveHost, "unix://")
	runner.ResolveStack = stackPathResolver(st)
	runner.CheckSource = stackSourceCheck(st)
	quarantine, err := secretbindings.NewQuarantine(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("local process quarantine unavailable: %w", err)
	}
	runner.ConfigureQuarantine(quarantine)
	variableStore, err := configvars.New(cfg.DataDir, st)
	if err != nil {
		return fmt.Errorf("init configuration variables: %w", err)
	}
	runner.Variables = variableStore

	// Wire up local agent. Persisted restrictions continue to apply even when
	// secret support is not configured for new operations.
	ag := agent.NewLocalAgent(eng, runner)
	secretState, err := openSecretState(cfg.DataDir, false)
	if err != nil {
		return fmt.Errorf("secret state unavailable")
	}
	if cfg.SourceHistoryDir != "" {
		if secretState == nil {
			return fmt.Errorf("source history requires the existing private protection-state directory; verify it offline")
		}
		runner.CheckSourceProtection = func(name string) error {
			return secretState.RequireNoSourceProtection(secretbindings.DeploymentID(name), filepath.Join(cfg.DataDir, "stacks"))
		}
	}
	if secretState != nil {
		defer secretState.Close()
		ag.SetSecretRecordLookup(func(stack string) (bool, error) {
			return secretState.SecretEnabled(secretbindings.DeploymentID(stack))
		})
	}
	runner.BeforeLegacyAction = legacySecretGate(st, eng, secretState)
	if secretState != nil {
		runner.BeforeLegacyValidate = legacySecretRecordGate(st, secretState)
	}
	if runner.InProcess, err = localValidateOptions(cfg.DataDir); err != nil {
		log.Printf("the editor cannot validate or format stacks on this machine: %v", err)
	}

	// Initialise git runner.
	gr := git.New()

	// Start server.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Brine's own agent deploys every stack on this machine. Opening Dill's
	// host package leaves a marker on the engine that a dill run by hand must
	// then respect. It is closed before the engine it reads. If it cannot start,
	// Brine still does, and nothing on this machine can be run: there is no
	// other way to deploy.
	own, err := startLocalAgent(cfg.DataDir, cfg.SecretsDir, cfg.HostHelperSocket, cfg.Engine, effectiveHost, docker, log.Printf)
	if err != nil {
		log.Printf("Brine's own agent did not start, so stacks on this machine cannot deploy: %v", err)
	} else {
		defer own.Close()
	}

	srv := server.New(cfg, ag, st, rs, gr, authn)
	srv.Version = version
	switch {
	case own == nil:
		srv.SetLocalDeploysOff(localAgentDidNotStart)
	case own.deployOff != "":
		// The agent still reads: the Containers tab and the stack list use it.
		srv.EnableLocalAgent(own.Client())
		srv.SetLocalDeploysOff(own.deployOff)
		log.Printf("stacks on this machine cannot deploy: %s", own.deployOff)
	default:
		srv.EnableLocalAgent(own.Client())
		srv.SetShutdownDrain(own.Drain)
		// What the agent refuses or handles differently is logged and shown,
		// never silent. It is found again at every start, after the stores it
		// reads are open, and finishes before they close.
		// Leaving run for any reason, an error included, stops the look first.
		var secretRecord func(string) (bool, error)
		if secretState != nil {
			secretRecord = func(stack string) (bool, error) {
				return secretState.SecretEnabled(secretbindings.DeploymentID(stack))
			}
		}
		in, closeInventory := openLocalInventory(cfg.DataDir, st, docker.ListContainers, docker.BindSources, secretRecord, filepath.Join(cfg.DataDir, "local-agent", "pkl-cache"))
		defer startLocalInventory(ctx, in, closeInventory, srv.NoteLocalInventory, log.Printf, time.Now)()
	}
	if cfg.AgentsEnabled {
		paired, err := openHosts(cfg)
		if err != nil {
			return err
		}
		defer paired.Close()
		// Agents' connections outlive HTTP shutdown unless they are closed.
		defer context.AfterFunc(ctx, paired.Close)()
		// A host on the engine Brine itself uses is refused.
		if own != nil {
			paired.SetOwnEngine(own.OwnEngine)
		}
		srv.AcceptAgents(paired)
		srv.EnableHosts(paired, paired)
	}
	return srv.Run(ctx)
}

var releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// openHosts opens the paired hosts. They are kept below the data directory, so
// that Brine's backups include them and the key that agents know Brine by.
func openHosts(cfg *config.Config) (*hosts.Manager, error) {
	image := cfg.AgentImage
	if image == "" {
		if !releaseVersion.MatchString(version) {
			return nil, fmt.Errorf("Brine %s is not a release, so it has no published image for other hosts; set --agent-image", version)
		}
		image = "ghcr.io/umayr/brine:" + version
	}
	paired, err := hosts.Open(filepath.Join(cfg.DataDir, "hosts"), image, log.Printf)
	if err != nil {
		return nil, fmt.Errorf("open paired hosts: %w", err)
	}
	paired.SetBrineVersion(version)
	return paired, nil
}

// openSecretState keeps known-secret restrictions even if strict mode is later
// disabled. Existing unsafe state is never silently ignored.
func openSecretState(dataDir string, create bool) (*secretbindings.Store, error) {
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(data, "secret-state")
	_, err = os.Lstat(root)
	if os.IsNotExist(err) {
		if !create {
			return nil, nil
		}
		if err := os.Mkdir(root, 0700); err != nil {
			return nil, err
		}
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return secretbindings.Open(root, filepath.Join(data, "stacks"))
}

// buildAuth resolves credentials and constructs the authenticator. Explicit
// flags/env win; otherwise credentials are loaded from (or created in) the
// data directory so restarts do not lock the operator out.
func buildAuth(cfg *config.Config) (*auth.Authenticator, error) {
	if cfg.NoAuth {
		log.Printf("warning: authentication disabled (--no-auth); do not expose this instance")
		return auth.New(auth.Config{NoAuth: true})
	}

	authn, created, path, err := auth.NewWithCredentials(auth.Config{
		User:          cfg.AuthUser,
		Password:      cfg.AuthPassword,
		APIToken:      cfg.APIToken,
		SecureCookies: cfg.SecureCookies,
		SessionTTL:    cfg.SessionTTL,
	}, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve credentials: %w", err)
	}
	if created {
		log.Printf("auth enabled: generated credentials at %s", path)
		log.Printf("  read credentials from the private file; they are not printed in logs")
	} else if path != "" {
		log.Printf("auth enabled: using credentials from %s", path)
	} else {
		log.Printf("auth enabled: using credentials from flags/env")
	}

	mailCfg := recoverymail.Config{Address: os.Getenv("BRINE_RECOVERY_SMTP_ADDR"), From: os.Getenv("BRINE_RECOVERY_SMTP_FROM"), Username: os.Getenv("BRINE_RECOVERY_SMTP_USER"), Password: os.Getenv("BRINE_RECOVERY_SMTP_PASSWORD")}
	ca := os.Getenv("BRINE_RECOVERY_SMTP_CA_PEM")
	if mailCfg != (recoverymail.Config{}) || ca != "" {
		var sender *recoverymail.Sender
		var e error
		if ca != "" {
			sender, e = recoverymail.NewWithRelayCA(mailCfg, ca)
		} else {
			sender, e = recoverymail.New(mailCfg)
		}
		if e != nil {
			return nil, e
		}
		if e = authn.EnableRecovery(sender); e != nil {
			return nil, e
		}
	}
	return authn, nil
}

// retiredFlags were removed with the SSH remote path and remote reveal. Fail
// with an explanation instead of the generic "flag provided but not defined".
var retiredFlags = map[string]bool{
	"remote-forward-dir":      true,
	"remote-reveal-enabled":   true,
	"remote-reveal-seed-path": true,
	"remote-reveal-audit-dir": true,
}

func rejectRetiredFlags(args []string) error {
	for _, arg := range args {
		if arg == "--" {
			return nil
		}
		name := strings.TrimLeft(arg, "-")
		if len(name) == len(arg) || len(arg)-len(name) > 2 {
			continue
		}
		name, _, _ = strings.Cut(name, "=")
		if retiredFlags[name] {
			return fmt.Errorf("-%s was removed: the SSH remote path and remote reveal are no longer supported; pair targets over HTTPS (existing registry and audit files are left untouched)", name)
		}
	}
	return nil
}
