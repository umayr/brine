package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// localDeployGitStack is the Git stack the local-deploys fixture adds, so that
// the page's Git push control can be exercised.
const localDeployGitStack = "repo"

// fixtureLocalDir reaches the synthetic agent as this machine.
type fixtureLocalDir struct{ local *agentlink.Local }

func (d fixtureLocalDir) Client(id string) (agentapi.HostServiceClient, error) {
	if id != hostdeploy.LocalHost {
		return nil, errors.New("no paired hosts in this fixture")
	}
	return d.local.Client(), nil
}

// enableFixtureLocalDeploys makes this machine's stacks deploy through a
// synthetic agent served in this process, as Brine's own agent is, so the stack
// pages render as they do with local deploys on. The agent describes itself and
// answers nothing else: nothing is planned, sent or run on an engine.
func enableFixtureLocalDeploys(h *web.Handler, st *store.FSStore, dir string) (func(), error) {
	repo, err := st.RepoDir(localDeployGitStack)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(repo, 0o700); err != nil {
		return nil, err
	}
	pkl := "amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nconfig {\n  name = \"repo\"\n  engine = \"docker\"\n}\n"
	if err = os.WriteFile(filepath.Join(repo, "compose.pkl"), []byte(pkl), 0o600); err != nil {
		return nil, err
	}
	if _, err = st.CreateFromGit(localDeployGitStack, &store.GitSource{URL: "https://example.invalid/fixture/repo.git", Branch: "main"}, "compose.pkl"); err != nil {
		return nil, err
	}
	service := &hosttest.Service{Description: &agentapi.DescribeResponse{Engine: &agentapi.EngineInfo{Id: "docker:fixture"}}}
	local, err := agentlink.ServeLocal(service, func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }, log.Printf)
	if err != nil {
		return nil, err
	}
	h.EnableHostDeploys(hostdeploy.New(fixtureLocalDir{local}, hostdeploy.NewStore(filepath.Join(dir, "host-deploys")), nil))
	h.EnableLocalDeploys()
	return local.Close, nil
}
