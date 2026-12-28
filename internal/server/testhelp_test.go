package server

import (
	"context"
	"net"
	"path/filepath"
	"testing"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// whole is d with an empty one of whatever it leaves out.
func whole(t testing.TB, d Deps) Deps {
	t.Helper()
	var err error
	// The default data folder is the home folder's, which every test would share.
	if d.Config == nil {
		d.Config = config.Default()
	}
	if !filepath.IsAbs(d.Config.DataDir) || d.Config.DataDir == config.Default().DataDir {
		d.Config.DataDir = t.TempDir()
	}
	// A test says which features are on, as options would: see withSwitches for
	// one that leaves them to Settings.
	if d.Config.Given == nil {
		d.Config.Given = map[string]bool{"webhooks-enabled": true, "metrics-history-enabled": true, "metrics": true, "console": true, "backup-dir": true}
	}
	if d.Config.BackupDir != "" {
		d.Config.BackupKeep = max(d.Config.BackupKeep, 1)
	}
	if d.Stacks == nil {
		d.Stacks, err = testutil.NewFSStore(d.Config.DataDir)
		testutil.OK(t, err)
	}
	if d.Recipes == nil {
		d.Recipes, err = store.NewFSRecipeStore(d.Config.DataDir)
		testutil.OK(t, err)
	}
	if d.Auth == nil {
		d.Auth, err = auth.New(auth.Config{NoAuth: true})
		testutil.OK(t, err)
	}
	if d.Git == nil {
		d.Git = git.Open(d.Config.DataDir)
	}
	if d.Git.Settings == nil {
		d.Git.Settings = git.OpenSettings(d.Config.DataDir)
	}
	if d.Hosts == nil {
		d.Hosts = &deploys.Hosts{}
	}
	d.Agent = hosttest.Local(t, d.Agent, d.Stacks, d.Config.DataDir)
	return d
}

// newServer is a server of d, made whole, whose stores close with the test.
func newServer(t testing.TB, d Deps) *Server {
	t.Helper()
	s, err := New(whole(t, d))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.close() })
	return s
}

// remake is s after a restart, with other parts.
func remake(t testing.TB, s *Server, change func(*Deps)) *Server {
	t.Helper()
	_ = s.close()
	d, on := s.Deps, *s.Hosts
	d.Hosts = &on
	change(&d)
	return newServer(t, d)
}

// runServer runs s on a free port until ctx ends.
func runServer(ctx context.Context, s *Server) error {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	return s.Run(ctx, listener)
}

// pairedWith has a server with these paired hosts.
func pairedWith(dir hosts.Directory, pairing hosts.Pairing) func(*Deps) {
	return func(d *Deps) { d.Hosts.Paired, d.Pairing = dir, pairing }
}
