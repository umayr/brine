package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/dill/host"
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
// operations, so that both mount the same files. bindRoot is where a stack's
// relative bind mounts resolve (see localBindRoot), and deploying needs it.
//
// Opening Dill's host package leaves a marker on the engine that a dill run by
// hand on the host must then respect, so it is opened only once local stacks
// deploy through this agent. Until then deploy is false, and Describe reports
// that the agent cannot deploy.
func startLocalAgent(dataDir, secretsDir, engineName, engineHost string, bindRoot func(string) (string, error), containers agenthost.Engine, logf func(format string, args ...any)) (*localAgent, error) {
	logf = prefixed("Brine's own agent: ", logf)
	deployOff := ""
	open, closeDeploy, err := localDeployOpener(dataDir, secretsDir, engineName, engineHost, bindRoot)
	if err != nil {
		logf("deploying is off: %v", err)
		deployOff = localDeploysOffReason(err)
	}
	a, err := serveLocalAgent(&agenthost.Service{
		Version: version, DillVersion: dillLibraryVersion(), Self: agenthost.OwnContainerID("/proc/self/mountinfo"),
		Access: deployAccess, Engine: containers, Kind: engineKind(engineName), Logf: logf,
	}, open, closeDeploy, logf)
	if a != nil {
		a.deployOff = deployOff
	}
	return a, err
}

// errNotUnixSocket is why Brine's own agent cannot deploy through an engine
// address that is not a local Unix socket.
var errNotUnixSocket = errors.New("the engine is not reached through a local Unix socket")

// Why local stacks cannot deploy, in the pages' words. The log has the detail.
const (
	localDeploysNeedUnixSocket = "Local deploys need a unix:// engine socket. With this engine address, Brine only reads the stacks on this machine"
	localDeploysCannotOpen     = "Brine's own agent cannot deploy. Brine's log says why"
	localAgentDidNotStart      = "Brine's own agent did not start, so stacks on this machine cannot deploy. Brine's log says why"
)

// localDeploysOffReason is why local stacks cannot deploy, in fixed words.
func localDeploysOffReason(err error) string {
	if errors.Is(err, errNotUnixSocket) {
		return localDeploysNeedUnixSocket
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

// localDeployOpener is deployOpener for Brine's own host: Dill's state, the Pkl
// cache and uploaded projects in <data>/local-agent, the secret files folder of
// local operations, and each stack's own files for its relative bind mounts.
func localDeployOpener(dataDir, secretsDir, engineName, engineHost string, bindRoot func(string) (string, error)) (func(context.Context) (*agenthost.Deploying, error), func(), error) {
	socket, isUnix := strings.CutPrefix(engineHost, "unix://")
	if !isUnix {
		return nil, nil, errNotUnixSocket
	}
	if bindRoot == nil {
		return nil, nil, errors.New("no folder for the stacks' bind mounts")
	}
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, nil, err
	}
	if secretsDir == "" {
		secretsDir = secretfiles.DefaultDir
	}
	return deployOpener(filepath.Join(data, "local-agent"), secretsDir, "pkl", engineName, socket, bindRoot, false)
}

// localBindRoot is where a local stack's relative bind mounts resolve when it
// deploys through Brine's own agent: the folder of the stack's files, the
// workspace or the Git folder, which is where the dill program resolves them.
// So a stack keeps its data when it moves between the two.
//
// Dill refuses a bind root that group or others can write. Git makes a
// checkout's folders with Brine's umask, so a Git folder loses group and other
// write here, before Dill sees it: a checkout made before is put right on its
// next plan or deploy. Only the folder itself changes; the folders in it, such
// as a bind mount's data, keep their modes. If it cannot be changed, Dill
// refuses the folder with its own reason.
func localBindRoot(st store.StackStore) func(string) (string, error) {
	return func(name string) (string, error) {
		stack, err := st.Get(name)
		if err != nil {
			return "", err
		}
		entry := filepath.FromSlash(stack.EffectiveEntrypoint())
		root, ok := strings.CutSuffix(stack.PklPath, string(filepath.Separator)+entry)
		if !ok || !filepath.IsAbs(root) || filepath.Join(root, entry) != stack.PklPath {
			return "", errors.New("the stack's files folder is not known")
		}
		if stack.Git != nil {
			if info, err := os.Lstat(root); err == nil && info.IsDir() && info.Mode().Perm()&0o022 != 0 {
				_ = os.Chmod(root, info.Mode().Perm()&^0o022)
			}
		}
		return root, nil
	}
}

// localValidateOptions locates Pkl and the Pkl cache for validating and
// formatting local stacks in Brine's process. The cache is the folder Brine's
// own agent deploys with.
func localValidateOptions(dataDir string) (*host.ValidateOptions, error) {
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		return nil, fmt.Errorf("pkl: %w", err)
	}
	if pkl, err = filepath.Abs(pkl); err != nil {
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
