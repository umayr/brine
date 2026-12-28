package web

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The header says nothing of an engine that works, and never takes one whose
// agent does not answer for one that does.
func TestEngineBadgeState(t *testing.T) {
	t.Parallel()
	r, dir := newLocalDeployRig(t)
	state := func() string {
		r.handler.localCache.at = time.Time{}
		return r.handler.ownEngineState(context.Background()).Label
	}
	if got := state(); got != "Working" {
		t.Fatalf("answering agent: %s", got)
	}
	w := r.do("GET", "/stacks/local/web", r.session, nil)
	if body := w.Body.String(); w.Code != 200 || strings.Contains(body, "shell-engine") {
		t.Fatalf("header: %d %s", w.Code, body)
	}
	dir.down = true
	if got := state(); got != "Unknown" {
		t.Fatalf("agent not answering: %s", got)
	}
	if body := r.do("GET", "/stacks/local/web", r.session, nil).Body.String(); !strings.Contains(body, `ui-mark-unknown" role="img" aria-label="Unknown"`) || !strings.Contains(body, `<span>docker</span></button>`) || !strings.Contains(body, "has not said how the engine is") {
		t.Fatalf("header with an engine that is not known: %s", body)
	}
}
