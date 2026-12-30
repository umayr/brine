package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/backup"
	"github.com/umayr/brine/internal/cli"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/selfupgrade"
	"github.com/umayr/brine/internal/server"
	"github.com/umayr/brine/internal/store"
)

var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %s\n", err)
		os.Exit(1)
	}
}

// isCommand reports whether args are for the command line and not the server.
func isCommand(args []string) bool {
	return len(args) > 1 && !strings.HasPrefix(args[1], "-")
}

// runCommand does a command of the command line, which talks to a running Brine.
func runCommand(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	home, _ := os.UserHomeDir()
	code := cli.Run(ctx, args, cli.Env{Getenv: os.Getenv, Home: home, Version: version, Out: os.Stdout, Err: os.Stderr})
	stop()
	os.Exit(code)
	return nil
}

func normalizeDataDir(cfg *config.Config) error {
	abs, err := filepath.Abs(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("invalid data directory")
	}
	cfg.DataDir = abs
	return nil
}

// imageDataDir is the data folder the image names when its user does not.
const imageDataDir = "/data"

// checkInImage refuses to keep state in a container that nobody gave a place for
// it, and says when no published port can reach Brine.
func checkInImage(cfg *config.Config, mountinfo string, logf func(string, ...any)) error {
	mounts, err := os.ReadFile(mountinfo)
	if err != nil {
		return nil // not known, so not refused
	}
	mounted := slices.ContainsFunc(strings.Split(string(mounts), "\n"), func(line string) bool {
		fields := strings.Fields(line) // mount ID, parent ID, device, root, mount point, ...
		return len(fields) > 4 && fields[4] == imageDataDir
	})
	if cfg.DataDir == imageDataDir && !mounted {
		return errors.New(`no data folder was given, so all of Brine's state would be lost with this container. Mount a host folder and name it with --data-dir, as "Docker" in the README shows`)
	}
	if ip := net.ParseIP(cfg.Bind); ip.IsLoopback() {
		logf("Brine listens on %s inside its container, where a published port does not reach it. Unless the container uses the host's network, add --bind 0.0.0.0", cfg.Bind)
	}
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
	pkl.UseVersion(version)
	if len(os.Args) > 1 && os.Args[1] == "agent" {
		return runAgent(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == selfupgrade.Command {
		return runUpgradeHelper(os.Args[2:])
	}
	if len(os.Args) > 1 && os.Args[1] == "licenses" {
		fmt.Print(host.PklLicenses())
		return nil
	}
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		// The image's HEALTHCHECK: asks the running Brine where it said it
		// listens, whatever --port and --bind it was given.
		return server.Healthcheck(context.Background(), 4*time.Second)
	}
	if isCommand(os.Args) {
		return runCommand(os.Args[1:])
	}
	cfg, asked, err := parseFlags()
	if err != nil {
		return err
	}
	if done, err := asked.do(cfg); done {
		return err
	}
	return serve(cfg, asked.given)
}

// parseFlags reads the command line.
func parseFlags() (*config.Config, *offline, error) {
	cfg, asked := config.Default(), &offline{}
	flag.StringVar(&cfg.Port, "port", cfg.Port, "HTTP listen port")
	flag.StringVar(&cfg.Bind, "bind", cfg.Bind, "HTTP listen IP (default loopback)")
	flag.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "directory for storing stack configs")
	flag.StringVar(&cfg.SettingsFile, "settings", cfg.SettingsFile, "Pkl file of settings, read at startup, that Settings cannot change (default: BRINE_SETTINGS)")
	flag.StringVar(&cfg.Engine, "engine", cfg.Engine, "container engine: docker or podman")
	flag.StringVar(&cfg.EngineSocket, "engine-socket", cfg.EngineSocket, "container engine socket/host, e.g. unix:///var/run/docker.sock")
	flag.BoolVar(&cfg.Console, "console", false, "let the owner open a shell in the containers on Brine's own host. Needs HTTPS (--secure-cookies) or a loopback address (default: off, switched in Settings)")
	flag.StringVar(&cfg.SecretProviders, "secret-providers", "", "absolute private operator policy of secret provider connections (Vault KV v2, Infisical, allowlisted files)")
	flag.StringVar(&cfg.SecretsDir, "secrets-dir", cfg.SecretsDir, "directory on this host where Dill reads secret files")
	flag.IntVar(&keepImages, "keep-images", keepImages, keepImagesUsage)
	flag.StringVar(&networkRange, "network-range", networkRange, networkRangeUsage)
	flag.BoolVar(&cfg.Dev, "dev", false, "dev mode: serve templates and static files from the repository (run from repo root)")
	flag.BoolVar(&cfg.Metrics, "metrics", false, "serve GET /metrics for Prometheus, to the metrics key (default: off, switched in Settings)")
	flag.StringVar(&cfg.AgentImage, "agent-image", "", "Brine image that other hosts run as their agent (default: this version's published image)")
	registerMetricsHistoryFlags(flag.CommandLine, cfg)
	flag.BoolVar(&cfg.WebhooksEnabled, "webhooks-enabled", false, "events to your own address and signed requests; --webhooks-enabled=false turns them off, and leaves alerts and schedules on (default: on, switched in Settings)")
	flag.IntVar(&cfg.WebhooksMaxPending, "webhooks-max-pending", 0, "maximum pending webhook deliveries (0: 10000, maximum 100000)")
	flag.DurationVar(&cfg.WebhooksRetention, "webhooks-retention", 0, "webhook event/delivery retention (0: 168h; range 24h–2160h)")
	flag.Func("webhooks-allow-private-cidr", "explicit private receiver subnet; repeatable; metadata, loopback and link-local remain forbidden", func(value string) error {
		cfg.WebhooksAllowPrivateCIDRs = append(cfg.WebhooksAllowPrivateCIDRs, value)
		return nil
	})

	flag.StringVar(&cfg.AuthUser, "auth-user", cfg.AuthUser, "admin username (default: stored or admin)")
	secretFlag(&cfg.AuthPassword, "auth-password", "admin `password` (default: BRINE_AUTH_PASSWORD, or generated and persisted)")
	secretFlag(&cfg.APIToken, "api-token", "bearer `token` for API clients (default: BRINE_API_TOKEN, or generated and persisted)")
	flag.BoolVar(&cfg.NoAuth, "no-auth", false, "disable authentication (local development only)")
	flag.BoolVar(&cfg.SecureCookies, "secure-cookies", false, "mark session cookies Secure (enable when serving over TLS)")
	flag.Func("trusted-proxy", "address or CIDR of a reverse proxy in front of Brine, whose X-Forwarded-For says who sent a request and X-Forwarded-Host which address it was for; repeatable", func(value string) error {
		proxy, err := auth.ParseProxy(value)
		if err != nil {
			return err
		}
		cfg.TrustedProxies = append(cfg.TrustedProxies, proxy)
		return nil
	})
	flag.StringVar(&cfg.OIDC.PublicURL, "public-url", "", "the address people open Brine at, for passkeys and sign-in through a provider (https, or http on loopback)")
	flag.StringVar(&cfg.OIDC.Issuer, "oidc-issuer", "", "OpenID Connect provider's issuer address; turns on sign-in through it")
	flag.StringVar(&cfg.OIDC.ClientID, "oidc-client-id", "", "client ID Brine has at the provider")
	flag.StringVar(&cfg.OIDC.ClientSecretFile, "oidc-client-secret-file", "", "private file (0600) holding the client secret")
	flag.StringVar(&cfg.OIDC.OwnerGroup, "oidc-owner-group", "", "provider group whose members are owners")
	flag.StringVar(&cfg.OIDC.DeployerGroup, "oidc-deployer-group", "", "provider group whose members are deployers")
	flag.StringVar(&cfg.OIDC.ViewerGroup, "oidc-viewer-group", "", "provider group whose members are viewers")
	flag.StringVar(&cfg.OIDC.GroupsClaim, "oidc-groups-claim", "", "claim that lists a person's groups (default \"groups\")")
	flag.DurationVar(&cfg.SessionTTL, "session-ttl", cfg.SessionTTL, "login session lifetime")
	flag.DurationVar(&cfg.RequestTimeout, "request-timeout", cfg.RequestTimeout, "timeout for ordinary HTTP handlers")
	flag.DurationVar(&cfg.DeployTimeout, "deploy-timeout", cfg.DeployTimeout, "timeout for deploy/teardown/git commands")

	flag.StringVar(&cfg.AuditDir, "audit-dir", "", "absolute directory for the audit log (default: <data-dir>/audit)")
	flag.Int64Var(&cfg.AuditMaxBytes, "audit-max-bytes", 0, "audit log size limit in bytes (0: 4 MiB; 64 KiB to 32 MiB); the oldest entries are dropped when full")
	flag.StringVar(&cfg.BackupDir, "backup-dir", "", "absolute private directory for snapshots of Brine's own state (default: <data-dir>/backups)")
	flag.DurationVar(&cfg.BackupInterval, "backup-interval", 0, "scheduled snapshot interval, at least 1m, 0 for manual only (default: 24h, or manual with --backup-dir and --backup-keep)")
	flag.IntVar(&cfg.BackupKeep, "backup-keep", 0, "verified snapshots to retain (default: 7)")
	flag.StringVar(&asked.restoreDrill, "restore-drill", "", "restore this snapshot into --restore-drill-dir, load it, report what matched and exit")
	flag.StringVar(&asked.restoreDrillDir, "restore-drill-dir", "", "new or empty private directory for --restore-drill")

	flag.BoolVar(&asked.version, "version", false, "print the version and the Pkl in use, and exit")
	flag.BoolVar(&asked.printSchema, "print-schema", false, "print the Dill schema that new stacks amend and exit")
	flag.BoolVar(&asked.resetPassword, "reset-owner-password", false, "offline: give the owner a new password, print it once, then exit")
	flag.BoolVar(&asked.resetFactors, "reset-second-factor", false, "offline: remove the local login's second factors and recovery codes, then exit")
	flag.Parse()
	asked.given = map[string]bool{}
	flag.Visit(func(f *flag.Flag) { asked.given[f.Name] = true })
	// Whatever stands behind a stray word is not read, and could be a flag.
	if flag.NArg() != 0 {
		return nil, nil, fmt.Errorf("unexpected argument %q; a flag that is only on or off takes its value as --flag=false", flag.Arg(0))
	}
	if keepImages < 0 {
		return nil, nil, fmt.Errorf("--keep-images must be 0 or more")
	}
	if err := checkNetworkRange(); err != nil {
		return nil, nil, err
	}
	return cfg, asked, nil
}

// secretFlag is a text flag whose value from the environment the help, which
// prints every other default, does not show.
func secretFlag(value *string, name, usage string) {
	flag.Func(name, usage, func(given string) error {
		*value = given
		return nil
	})
}

// offline is what the flags ask for instead of a server.
type offline struct {
	resetPassword, resetFactors, version, printSchema bool
	restoreDrill, restoreDrillDir                     string
	given                                             map[string]bool // the flags on the command line
}

// do does what was asked, and reports whether anything was.
func (o *offline) do(cfg *config.Config) (done bool, err error) {
	switch {
	case o.resetPassword:
		return true, resetOwnerPassword(flag.CommandLine, cfg.DataDir, cfg.AuthPassword, os.Stdout)
	case o.resetFactors:
		return true, resetSecondFactor(flag.CommandLine, cfg, os.Stdout)
	case o.version:
		data, err := filepath.Abs(cfg.DataDir)
		if err != nil {
			return true, fmt.Errorf("invalid data directory")
		}
		fmt.Printf("%s\n%s\n", version, host.AboutPkl(context.Background(), pklFolder(data)))
		return true, nil
	case o.printSchema:
		fmt.Println(pkl.SchemaURI)
		return true, nil
	case o.restoreDrill == "" && o.restoreDrillDir == "":
		return false, nil
	case o.restoreDrill == "" || o.restoreDrillDir == "":
		return true, fmt.Errorf("--restore-drill and --restore-drill-dir are required together")
	}
	target, err := filepath.Abs(o.restoreDrillDir)
	if err != nil {
		return true, fmt.Errorf("invalid restore drill directory")
	}
	return true, backup.Drill(context.Background(), o.restoreDrill, target, os.Stdout)
}

// serve opens what Brine is made of, and answers until it is told to stop.
func serve(cfg *config.Config, given map[string]bool) error {
	cfg.Version, cfg.Given = version, given
	if err := normalizeDataDir(cfg); err != nil {
		return err
	}
	// With a settings file, what it gives is checked with the rest, below.
	if cfg.SettingsFile == "" {
		if err := cfg.Validate(); err != nil {
			return err
		}
	}
	if os.Getenv(server.HealthAddressFileEnv) != "" { // set in the image
		if err := checkInImage(cfg, "/proc/self/mountinfo", log.Printf); err != nil {
			return err
		}
	}
	// Before anything reads or changes the data folder: one Brine per folder.
	instance, err := lockInstance(cfg.DataDir, true)
	if err != nil {
		return err
	}
	defer instance.Close()
	settings, err := loadSettings(cfg, given)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	log.Printf("warning: container engine socket access can grant host-level privileges; use an isolated target")

	d := server.Deps{Config: cfg, Settings: settings, Git: git.Open(cfg.DataDir), Hosts: &deploys.Hosts{}}
	if d.Auth, err = buildAuth(cfg, os.Stderr); err != nil {
		return err
	}
	if d.Stacks, err = store.NewFSStore(cfg.DataDir); err != nil {
		return fmt.Errorf("init store: %w", err)
	}
	d.Stacks.RemoveAbandoned()
	if d.Recipes, err = store.NewFSRecipeStore(cfg.DataDir); err != nil {
		return fmt.Errorf("init recipe store: %w", err)
	}
	if cfg.Engine != "docker" && cfg.Engine != "podman" {
		return fmt.Errorf("unsupported engine %q (supported: docker, podman)", cfg.Engine)
	}
	engineHost := effectiveEngineHost(cfg)
	docker, err := engine.NewDockerEngineWithHost(engineHost)
	if err != nil {
		return fmt.Errorf("init %s engine (%s): %w", cfg.Engine, engineHost, err)
	}
	defer docker.Close()
	runner, err := localRunner(cfg, engineHost, d.Stacks)
	if err != nil {
		return err
	}
	local := agent.NewLocalAgent(docker, runner)
	local.SetSelf(ownContainerID())
	d.Agent = local

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Brine's own agent deploys every stack on this machine. Opening Dill's
	// host package leaves a marker on the engine that a dill run by hand must
	// then respect. It is closed before the engine it reads. If it cannot start,
	// Brine still does, and nothing on this machine can be run: there is no
	// other way to deploy.
	own, err := startLocalAgent(cfg.DataDir, cfg.SecretsDir, cfg.Engine, engineHost, docker, log.Printf)
	switch {
	case err != nil:
		log.Printf("Brine's own agent did not start, so stacks on Brine's own host cannot deploy: %v", err)
		d.Hosts.LocalOff = localAgentDidNotStart
	case own.deployOff != "":
		// The agent still reads: the Containers tab and the stack list use it.
		log.Printf("stacks on Brine's own host cannot deploy: %s", own.deployOff)
		d.Hosts.LocalOff = own.deployOff
	default:
		d.Drain = own.Drain
	}
	if own != nil {
		defer own.Close()
		d.Hosts.Local = own.Client()
	}
	// Paired hosts. An agent has no account and Brine's own sign-in is what
	// guards adding one, so there are none without it.
	if !cfg.NoAuth {
		paired, err := openHosts(cfg, own)
		if err != nil {
			return err
		}
		defer paired.Close()
		// Agents' connections outlive HTTP shutdown unless they are closed.
		defer context.AfterFunc(ctx, paired.Close)()
		d.Hosts.Paired, d.Pairing, d.Links = paired, paired, paired
		if agentImage(cfg) == "" {
			d.PairingOff = "This build of Brine has no published image for hosts: restart it with --agent-image set to one they can pull."
		}
	}

	// Before anything works in the background: with the port taken, Brine ends
	// here and cuts nothing off.
	listener, err := server.Listen(cfg)
	if err != nil {
		return err
	}
	defer listener.Close()
	srv, err := server.New(d)
	if err != nil {
		return err
	}
	return srv.Run(ctx, listener)
}

// localRunner reads and checks the stacks on this machine, with their variables.
func localRunner(cfg *config.Config, engineHost string, stacks *store.FSStore) (*dill.Runner, error) {
	runner := &dill.Runner{
		Engine: cfg.Engine, Socket: strings.TrimPrefix(engineHost, "unix://"),
		ResolveStack: stackPathResolver(stacks), CheckSource: stackSourceCheck(stacks),
	}
	var err error
	if runner.Variables, err = configvars.New(cfg.DataDir, stacks); err != nil {
		return nil, fmt.Errorf("init configuration variables: %w", err)
	}
	if runner.InProcess, err = localValidateOptions(cfg.DataDir); err != nil {
		log.Printf("the editor cannot validate or format stacks on Brine's own host: %v", err)
	}
	return runner, nil
}

var releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// agentImage is the image that other hosts run, or "" when none is set and this
// build is not a release, so has no published one.
func agentImage(cfg *config.Config) string {
	if cfg.AgentImage != "" {
		return cfg.AgentImage
	}
	return publishedImage()
}

// publishedImage is the image of this release, or "" for another build.
func publishedImage() string {
	if !releaseVersion.MatchString(version) {
		return ""
	}
	return "ghcr.io/umayr/brine:" + version
}

// openHosts opens the paired hosts. They are kept below the data directory, so
// that Brine's backups include them and the key that agents know Brine by. A
// host on the engine that own, Brine's own agent, serves is refused; own is nil
// where that agent did not start.
func openHosts(cfg *config.Config, own *localAgent) (*hosts.Manager, error) {
	o := hosts.Options{Image: agentImage(cfg), Version: version, NetworkRange: networkRange, Logf: log.Printf}
	if own != nil {
		o.OwnEngine = own.OwnEngine
	}
	paired, err := hosts.Open(filepath.Join(cfg.DataDir, "hosts"), o)
	if err != nil {
		return nil, fmt.Errorf("open paired hosts: %w. %s", err, config.StateAdvice)
	}
	return paired, nil
}

// buildAuth resolves credentials and constructs the authenticator. Explicit
// flags/env win; otherwise credentials are loaded from (or created in) the
// data directory so restarts do not lock the operator out. Secrets made now are
// written to out, not the log, and never again.
func buildAuth(cfg *config.Config, out io.Writer) (*auth.Authenticator, error) {
	if cfg.NoAuth {
		if cfg.OIDC.Set() {
			return nil, fmt.Errorf("sign-in through a provider needs authentication; remove --no-auth")
		}
		log.Printf("warning: authentication disabled (--no-auth); do not expose this instance")
		return auth.New(auth.Config{NoAuth: true})
	}

	authn, generated, path, err := auth.NewWithCredentials(auth.Config{
		User:          cfg.AuthUser,
		Password:      cfg.AuthPassword,
		APIToken:      cfg.APIToken,
		SecureCookies: cfg.SecureCookies,
		SessionTTL:    cfg.SessionTTL,
	}, cfg.DataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve credentials in %s: %w%s", cfg.DataDir, err, dataDirRule(err))
	}
	log.Printf("auth enabled: flags and environment first, then %s", path)
	// Before anything below can stop the start: they are saved by now.
	if generated.Password != "" || generated.APIToken != "" {
		fmt.Fprintf(out, "\nSave these now. Brine stores only hashes and will not show them again.\n  username:  %s\n", generated.User)
		if generated.Password != "" {
			fmt.Fprintf(out, "  password:  %s\n", generated.Password)
		}
		if generated.APIToken != "" {
			fmt.Fprintf(out, "  API token: %s\n", generated.APIToken)
		}
		fmt.Fprintln(out)
	}
	// Each file is loaded by its own call: one that cannot be read turns off only
	// what it keeps, and Brine starts.
	if err := authn.EnablePeople(cfg.DataDir); err != nil {
		log.Printf("personal API tokens are not accepted and nobody can sign in through a provider: %v. %s", err, config.StateAdvice)
	}
	if err := authn.EnableLimitedTokens(cfg.DataDir); err != nil {
		log.Printf("tokens limited to stacks are not accepted: %v. %s", err, config.StateAdvice)
	}
	if err := authn.EnableFactors(cfg.DataDir); err != nil {
		log.Printf("nobody can sign in with the local password: %v: inspect the file, or stop Brine and remove the second factors with brine --reset-second-factor --data-dir %s. %s", err, cfg.DataDir, config.StateAdvice)
	}
	switch {
	case cfg.OIDC.Set():
		if err := authn.EnableOIDC(cfg.OIDC); err != nil {
			return nil, err
		}
		log.Printf("sign-in through %s is on", cfg.OIDC.Issuer)
	case cfg.OIDC.PublicURL != "":
		if err := authn.SetPublicURL(cfg.OIDC.PublicURL); err != nil {
			return nil, err
		}
	}
	return authn, nil
}

// dataDirRule says what to do when the data folder or its state was refused.
func dataDirRule(err error) string {
	switch {
	case errors.Is(err, auth.ErrCredentialDocument):
		return ". " + config.StateAdvice
	case !errors.Is(err, auth.ErrCredentialState):
		return ""
	}
	return " (the folder must belong to the user Brine runs as, with mode 0700; its files 0600; nobody else may write to a folder above it, and none may be a symlink)"
}
