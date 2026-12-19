package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agenthost"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/secretfiles"
)

// localAgentDrain is how long a stopping Brine waits for deploys that its own
// agent is running. Dill records the outcome of one that is still running.
const localAgentDrain = 3 * time.Minute

// localAgent is Brine's own host, served by an agent inside Brine's process
// with deploy access. Running Brine is the host's approval, so there is no
// pairing. Nothing calls it yet, and it does not open Dill's host package:
// local stacks run through the dill program until every local feature works
// through the agent.
type localAgent struct {
	service     *agenthost.Service
	link        *agentlink.Local
	stop        context.CancelFunc
	opening     sync.WaitGroup
	closeDeploy func()
	logf        func(format string, args ...any)
}

func deployAccess() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }

// startLocalAgent starts Brine's own agent for the engine Brine reads. It can
// always read. With deploy, it also deploys once Dill's host package has
// opened, which is retried while the engine does not answer; its folders are
// then kept in the data directory, and its secret files are those of local
// operations, so that both mount the same files.
//
// Opening Dill's host package leaves a marker on the engine that a dill run by
// hand on the host must then respect, so it is opened only once local stacks
// deploy through this agent. Until then deploy is false, and Describe reports
// that the agent cannot deploy.
func startLocalAgent(dataDir, secretsDir, engineName, engineHost string, deploy bool, containers agenthost.Engine, logf func(format string, args ...any)) (*localAgent, error) {
	logf = prefixed("Brine's own agent: ", logf)
	var open func(context.Context) (*agenthost.Deploying, error)
	var closeDeploy func()
	if deploy {
		var err error
		if open, closeDeploy, err = localDeployOpener(dataDir, secretsDir, engineName, engineHost); err != nil {
			logf("deploying is off: %v", err)
		}
	}
	return serveLocalAgent(&agenthost.Service{
		Version: version, DillVersion: dillLibraryVersion(), Self: agenthost.OwnContainerID("/proc/self/mountinfo"),
		Access: deployAccess, Engine: containers, Kind: engineKind(engineName), Logf: logf,
	}, open, closeDeploy, logf)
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
// cache and uploaded projects in <data>/local-agent, and the secret files
// folder of local operations.
func localDeployOpener(dataDir, secretsDir, engineName, engineHost string) (func(context.Context) (*agenthost.Deploying, error), func(), error) {
	socket, isUnix := strings.CutPrefix(engineHost, "unix://")
	if !isUnix {
		return nil, nil, errors.New("the engine is not reached through a local Unix socket")
	}
	data, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, nil, err
	}
	if secretsDir == "" {
		secretsDir = secretfiles.DefaultDir
	}
	return deployOpener(filepath.Join(data, "local-agent"), secretsDir, "pkl", engineName, socket)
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

// Close waits for running deploys, up to localAgentDrain, then stops the agent.
func (a *localAgent) Close() {
	if !a.service.Shutdown(localAgentDrain) {
		a.logf("a deploy was still running; Dill records its outcome")
	}
	a.stop()
	a.opening.Wait()
	a.link.Close()
	if a.closeDeploy != nil {
		a.closeDeploy()
	}
}
