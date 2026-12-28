package main

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/core"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/orchestrator/enginetest"
	"github.com/umayr/brine/dill/internal/takeover"
)

// heldEngine has the containers of an app that Dill did not make.
type heldEngine struct{ enginetest.Empty }

func (heldEngine) Identity(context.Context) (string, string, uint32, error) {
	return "daemon", "/graph", 1000, nil
}

func (heldEngine) ListHostContainers(context.Context) ([]orchestrator.HostContainer, error) {
	var out []orchestrator.HostContainer
	for _, service := range []string{"web", "db"} {
		out = append(out, orchestrator.HostContainer{ID: service + "-id", Name: "shop-" + service + "-1", Running: true, Image: "example.test/" + service,
			Labels: map[string]string{"com.docker.compose.project": "shop", "com.docker.compose.service": service}})
	}
	return out, nil
}

func TestChooseTakeOver(t *testing.T) {
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "example.test/web", ContainerName: "shop-web-1"}, "db": {Image: "example.test/db", ContainerName: "shop-db-1"}}}
	previous := takeOverAnswer
	t.Cleanup(func() { takeOverAnswer = previous })
	for name, test := range map[string]struct {
		flag   []string
		answer string // "" is nobody to ask
		dryRun bool
		taken  int
		want   string
	}{
		"asked and agreed":  {answer: "y\n", taken: 2},
		"asked and refused": {answer: "\n", want: "nothing was taken over"},
		"end of input":      {answer: "n", want: "nothing was taken over"},
		"cannot ask":        {want: "--take-over=shop-"},
		"named":             {flag: []string{"shop-web-1", "shop-db-1"}, taken: 2},
		"one named":         {flag: []string{"shop-web-1"}, want: "name all"},
		"another named":     {flag: []string{"shop-web-1", "shop-db-1", "proxy"}, want: `"proxy" is not`},
		"dry run":           {dryRun: true, taken: 2},
	} {
		takeOverAnswer = func(context.Context) io.Reader {
			if test.answer == "" {
				return nil
			}
			return strings.NewReader(test.answer)
		}
		stdout, err := os.CreateTemp(t.TempDir(), "out")
		if err != nil {
			t.Fatal(err)
		}
		opts := commandOptions{takeOver: takeOverFlag{set: true, names: test.flag}, DryRun: test.dryRun}
		real := os.Stdout
		os.Stdout = stdout
		taken, err := chooseTakeOver(context.Background(), opts, heldEngine{}, takeover.Scope{Stack: "shop", Config: cfg})
		os.Stdout = real
		out, readErr := os.ReadFile(stdout.Name())
		if stdout.Close(); readErr != nil {
			t.Fatal(readErr)
		}
		if len(taken) != test.taken || (err == nil) != (test.want == "") || err != nil && !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v %v", name, taken, err)
		}
		if !strings.Contains(string(out), "shop-web-1 (service web, image example.test/web)") {
			t.Errorf("%s: the containers are not listed: %q", name, out)
		}
	}
}

// A take-over that did not end blocks up until it is recovered.
func TestTakeOverRecordBlocks(t *testing.T) {
	ctx := context.Background()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	engine := heldEngine{}
	none := hostStack{release: func() {}}
	store, err := takeOverRecord(ctx, engine, "docker", "shop", none, true)
	if err != nil || store.engineID == "" {
		t.Fatal(store, err)
	}
	if err := takeover.Begin(store.dir, store.engineID, "shop", "", []core.Taken{{ID: "web-id", Name: "shop-web-1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := takeOverRecord(ctx, engine, "docker", "shop", none, false); !errors.Is(err, orchestrator.ErrInterruptedUpdate) {
		t.Fatal(err)
	}
	if _, err := takeOverRecord(ctx, engine, "docker", "other", none, false); err != nil {
		t.Fatal(err)
	}
}

// Without --take-over, running containers of the app refuse an up.
func TestUpRefusesBesideTheApp(t *testing.T) {
	cfg := &config.DillConfig{Services: map[string]*config.Service{"web": {Image: "example.test/web", ContainerName: "shop-web-1"}, "db": {Image: "example.test/db", ContainerName: "shop-db-1"}}}
	err := refuseBeside(context.Background(), heldEngine{}, takeover.Scope{Stack: "shop", Config: cfg})
	if err == nil || !strings.Contains(err.Error(), "shop-web-1") || !strings.Contains(err.Error(), "--take-over") {
		t.Fatal(err)
	}
	if err := refuseBeside(context.Background(), enginetest.Empty{}, takeover.Scope{Stack: "shop", Config: cfg}); err != nil {
		t.Fatal(err)
	}
}
