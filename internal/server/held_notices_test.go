package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/testutil"
)

// A move names another host and links to a page that is closed to a held person.
func TestAHeldPersonIsToldOnlyThatAStackIsBeingMoved(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	file := filepath.Join(f.dataDir, "moves", string(f.mine.ID)+".json")
	record, err := json.Marshal(moves.Move{ID: "move1", Stack: f.mine.ID, Identity: webhookStackID(f.mine), Name: heldMine, State: moves.Moving,
		From: moves.Host{ID: "local", Name: "local"}, To: moves.Host{ID: "h9", Name: foreign}, Started: time.Now()})
	testutil.OK(t, err)
	for _, c := range []struct{ file, page, row, role string }{
		{string(record), "Being moved", "being moved", foreign},
		{"not json", "Move not readable", "its move cannot be read", "/move"},
	} {
		testutil.Write(t, file, c.file)
		f.s = remake(t, f.s, func(*Deps) {})
		if got := f.get("/stacks/local/"+heldMine, &f.owner).Body.String(); !strings.Contains(got, c.role) {
			t.Fatal("the owner is not shown", c.role)
		}
		for path, want := range map[string]string{"/stacks/local/" + heldMine: c.page, "/web/stacks": c.row} {
			got := f.get(path, &p).Body.String()
			if !strings.Contains(got, want) {
				t.Errorf("%s lacks %q", path, want)
			}
			for _, not := range []string{foreign, "/move", "moving to", "Moving to", "moves.json", "record cannot be read"} {
				if strings.Contains(got, not) {
					t.Errorf("%s shows %q", path, not)
				}
			}
		}
	}
}

// busyEngine holds a file of logs open until it is let go.
type busyEngine struct {
	heldEngine
	opened, release chan struct{}
}

func (e busyEngine) ReadTimedLogs(context.Context, string, engine.LogOptions) (io.ReadCloser, error) {
	e.opened <- struct{}{}
	<-e.release
	return io.NopCloser(strings.NewReader("")), nil
}

// Another's file of logs is not told of.
func TestAHeldPersonIsNotToldWhoSavesLogs(t *testing.T) {
	f := newHeldFixture(t)
	p := f.held(t, "vera", stackLine(f.mine, auth.LevelView))
	busy := busyEngine{opened: make(chan struct{}, 4), release: make(chan struct{})}
	f.s = remake(t, f.s, func(d *Deps) { d.Agent = agent.NewLocalAgent(busy, dill.New()) })
	save := func(as principal, stack string) (int, string) {
		w := f.postAs(as, "/web/stacks/local/"+stack+"/logs/save", url.Values{"what": {"span"}, "span": {"1h"}})
		return w.Code, w.Body.String()
	}
	done := make(chan struct{})
	go func() { defer close(done); save(f.owner, heldOther) }()
	select {
	case <-busy.opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the other file was not begun")
	}
	code, got := save(p, heldMine)
	close(busy.release)
	<-done
	if code != http.StatusTooManyRequests || got != "Try again shortly.\n" {
		t.Errorf("%d %q", code, got)
	}
}
