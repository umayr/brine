package web

import (
	"context"
	"strings"
	"testing"
	"time"
)

// The header says what Brine's own agent reports of its engine, and never that
// it works when the agent does not answer.
func TestEngineBadgeState(t *testing.T) {
	r, dir := newLocalDeployRig(t)
	state := func() string {
		r.handler.localCache.at = time.Time{}
		return r.handler.ownEngineState(context.Background()).Label
	}
	if got := state(); got != "Working" {
		t.Fatalf("answering agent: %s", got)
	}
	w := r.do("GET", "/stacks/web", r.session, nil)
	if body := w.Body.String(); !strings.Contains(body, `<span class="ui-app-engine">docker</span>`) ||
		!strings.Contains(body, `<span class="ui-state ui-state-ok"><span class="ui-mark ui-mark-ok" aria-hidden="true"></span><span class="ui-word ui-word-ok">Working</span></span>`) || strings.Contains(body, "configured only") {
		t.Fatalf("header: %d %s", w.Code, body)
	}
	dir.down = true
	if got := state(); got != "Unknown" {
		t.Fatalf("agent not answering: %s", got)
	}
}
