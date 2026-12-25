package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
)

// The budget of a stopping Brine, inside a container's --stop-timeout of 200s:
// deploys its own agent is running get localAgentDrain to finish; those still
// running then are cancelled, and everything, the steps Dill is in and the
// workers waiting for them, must end by localAgentShutdown after the drain
// began, so their outcome can be recorded as cancelled. One still running then
// may be recorded as unknown. HTTP shutdown takes up to 10s more, so Brine
// always exits on its own. A Close without a Drain gives localAgentCancelGrace.
const (
	localAgentDrain       = 150 * time.Second
	localAgentShutdown    = 190 * time.Second
	localAgentCancelGrace = 40 * time.Second
)

// localAgent is Brine's own host, served by an agent inside Brine's process
// with deploy access. Running Brine is the host's approval, so there is no
// pairing. Every stack on this machine deploys through it. If it cannot
// deploy, it still reads, and the pages say why nothing can be run.
type localAgent struct {
	service     *agenthost.Service
	link        *agentlink.Local
	stop        context.CancelFunc
	opening     sync.WaitGroup
	closeDeploy func()
	logf        func(format string, args ...any)
	// deployOff says, for the pages, why this agent cannot deploy; empty when
	// it can.
	deployOff string
	// own is the last answer naming the engine this agent serves.
	own atomic.Pointer[cachedOwn]
	// deadline is when a stopping Brine's wait ends, set when Drain begins.
	deadline atomic.Pointer[time.Time]
}

func deployAccess() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }

// startLocalAgent starts Brine's own agent for the engine Brine reads. It can
// always read. With deploy, it also deploys once Dill's host package has
// opened, which is retried while the engine does not answer; its folders are
// then kept in the data directory, and its secret files are those of local
// operations, so that both mount the same files. A stack's relative bind mounts
// resolve in <data>/local-agent/stacks/<stack>, as on a paired host: Dill puts
// the project's bound files there on each up, so an edited file restarts its
// service, and a container's data lands there, not in the stack's own files.
//
// Opening Dill's host package leaves a marker on the engine that a dill run by
// hand on the host must then respect, so it is opened only once local stacks
// deploy through this agent. Until then deploy is false, and Describe reports
// that the agent cannot deploy.
func startLocalAgent(dataDir, secretsDir, engineName, engineHost string, containers agenthost.Engine, logf func(format string, args ...any)) (*localAgent, error) {
	warnf := logf
	logf = prefixed("Brine's own agent: ", logf)
	deployOff := ""
	service := &agenthost.Service{
		Version: version, DillVersion: version, Self: ownContainerID(),
		Access: deployAccess, Engine: containers, Kind: engineKind(engineName), Logf: logf,
		OwnDataFolder: true,
	}
	open, closeDeploy, err := localDeployOpener(dataDir, secretsDir, engineName, engineHost, service.HelperImage(publishedImage()))
	if err != nil {
		logf("deploying is off: %v", err)
		deployOff = localDeploysOffReason(err)
	}
	a, err := serveLocalAgent(service, open, closeDeploy, logf)
	if a != nil {
		a.deployOff = deployOff
		a.opening.Add(1)
		go func() {
			defer a.opening.Done()
			warnUnmountedData(service, dataDir, warnf)
		}()
	}
	return a, err
}

// ownContainerID is the ID of the container Brine runs in, or "".
var ownContainerID = func() string { return agenthost.OwnContainerID("/proc/self/mountinfo") }

// warnUnmountedData says once, at startup, that what Brine saves is lost with
// its container.
func warnUnmountedData(service *agenthost.Service, dataDir string, logf func(format string, args ...any)) {
	data, err := filepath.Abs(dataDir)
	if err != nil || !service.InOwnLayer(context.Background(), data) {
		return
	}
	logf(`warning: the data folder %s is not on a mount: everything saved there is lost when this container is removed. Mount a host folder there, as "Docker" in the README shows`, data)
}

// errNotUnixSocket is why Brine's own agent cannot deploy through an engine
// address that is not a local Unix socket.
var errNotUnixSocket = errors.New("the engine is not reached through a local Unix socket")

// errNoPkl is why an agent cannot deploy without a Pkl that runs.
var errNoPkl = errors.New("no Pkl")

// Why local stacks cannot deploy, in the pages' words. The log has the detail.
const (
	localDeploysNeedUnixSocket = "Local deploys need a unix:// engine socket. With this engine address, Brine only reads the stacks on its own host"
	localDeploysNeedPkl        = "No Pkl runs on this host, so nothing here can be planned or deployed (on Alpine and other systems without glibc, use the Brine image). Brine's log says why"
	localDeploysCannotOpen     = "Brine's own agent cannot deploy. Brine's log says why"
	localAgentDidNotStart      = "Brine's own agent did not start, so stacks on Brine's own host cannot deploy. Brine's log says why"
)

// localDeploysOffReason is why local stacks cannot deploy, in fixed words.
func localDeploysOffReason(err error) string {
	if errors.Is(err, errNotUnixSocket) {
		return localDeploysNeedUnixSocket
	}
	if errors.Is(err, errNoPkl) {
		return localDeploysNeedPkl
	}
	return localDeploysCannotOpen
}

func engineKind(name string) agentapi.EngineKind {
	if name == "podman" {
		return agentapi.EngineKind_ENGINE_KIND_PODMAN
	}
	return agentapi.EngineKind_ENGINE_KIND_DOCKER
}

func prefixed(prefix string, logf func(format string, args ...any)) func(format string, args ...any) {
	return func(format string, args ...any) { logf(prefix+format, args...) }
}

// pklFolder is where the Pkl inside this program is unpacked: in the data
// folder, which a service account without a home has too, and which Brine's
// backups leave out.
func pklFolder(data string) string { return filepath.Join(data, "pkl") }

// localDeployOpener is deployOpener for Brine's own host: Dill's state, the Pkl
// cache and uploaded projects in <data>/local-agent, the secret files folder of
// local operations, and a folder for each stack's relative bind mounts.
func localDeployOpener(dataDir, secretsDir, engineName, engineHost string, image func(context.Context) (string, error)) (func(context.Context) (*agenthost.Deploying, error), func(), error) {
	socket, isUnix := strings.CutPrefix(engineHost, "unix://")
	if !isUnix {
		return nil, nil, errNotUnixSocket
	}
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, nil, err
	}
	if secretsDir == "" {
		secretsDir = secretfiles.DefaultDir
	}
	dir := filepath.Join(data, "local-agent")
	return deployOpener(dir, secretsDir, "", pklFolder(data), engineName, socket, pairedBindRoot(dir), true, image)
}

// localValidateOptions locates Pkl and the Pkl cache for validating and
// formatting local stacks in Brine's process. The cache is the folder Brine's
// own agent deploys with.
func localValidateOptions(dataDir string) (*host.ValidateOptions, error) {
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	pkl, _, err := host.FindPkl(context.Background(), "", pklFolder(data))
	if err != nil {
		return nil, err
	}
	cache := filepath.Join(data, "local-agent", "pkl-cache")
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(cache, 0o700); err != nil {
		return nil, err
	}
	return &host.ValidateOptions{PklPath: pkl, PklCacheDir: cache}, nil
}

// serveLocalAgent serves service in this process. open, if set, is retried
// until Dill's host package opens.
func serveLocalAgent(service *agenthost.Service, open func(context.Context) (*agenthost.Deploying, error), closeDeploy func(), logf func(format string, args ...any)) (*localAgent, error) {
	link, err := agentlink.ServeLocal(service, service.Access, logf)
	if err != nil {
		if closeDeploy != nil {
			closeDeploy()
		}
		return nil, fmt.Errorf("serve Brine's own agent: %w", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	a := &localAgent{service: service, link: link, stop: stop, closeDeploy: closeDeploy, logf: logf}
	if open != nil {
		a.opening.Add(1)
		go func() {
			defer a.opening.Done()
			agenthost.KeepOpen(ctx, service, open, logf)
		}()
	}
	return a, nil
}

// Client reaches Brine's own agent until Close.
func (a *localAgent) Client() agentapi.HostServiceClient { return a.link.Client() }

// ownEngineFor is how long an answer naming Brine's own engine is reused, so
// that checking every host on every tick does not ask the engine each time.
const ownEngineFor = time.Minute

// cachedOwn is an answer naming the engine, and when it was read.
type cachedOwn struct {
	engine hosts.OwnEngine
	at     time.Time
}

// OwnEngine says which engine this agent serves, for refusing a paired host on
// the same one. An answer that names the engine is reused for ownEngineFor; a
// failure or an unnamed engine is never kept.
func (a *localAgent) OwnEngine(ctx context.Context) (hosts.OwnEngine, error) {
	if c := a.own.Load(); c != nil && time.Since(c.at) < ownEngineFor {
		return c.engine, nil
	}
	d, err := a.Client().Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return hosts.OwnEngine{}, err
	}
	own := hosts.OwnEngine{ID: d.GetEngine().GetId(), Hostname: d.GetHost().GetHostname(), Container: a.service.Self}
	if own.ID != "" {
		a.own.Store(&cachedOwn{engine: own, at: time.Now()})
	}
	return own, nil
}

// Drain is the first thing a stopping Brine does: the agent takes no new work
// and the deploys it is running finish, for up to localAgentDrain. Brine still
// answers meanwhile, so the deploys can be followed. Those still running after
// it are cancelled.
func (a *localAgent) Drain() (deadline time.Time) {
	deadline = time.Now().Add(localAgentShutdown)
	a.deadline.Store(&deadline)
	if !a.service.Drain(localAgentDrain, a.logf) {
		a.logf("a deploy was still running after %s, so it was cancelled; Dill records its outcome", localAgentDrain)
	}
	return deadline
}

// Close stops the agent. A deploy still running, one Drain cancelled or any
// when Drain was not called, is cancelled and gets until the deadline Drain
// set to end, or localAgentCancelGrace without a Drain.
func (a *localAgent) Close() {
	wait := localAgentCancelGrace
	if d := a.deadline.Load(); d != nil {
		wait = max(time.Until(*d), 0)
	}
	if !a.service.Shutdown(wait) {
		a.logf("a deploy was still running after it was cancelled, at the end of Brine's stop; its outcome may be recorded as unknown")
	}
	a.stop()
	a.opening.Wait()
	a.link.Close()
	if a.closeDeploy != nil {
		a.closeDeploy()
	}
}
