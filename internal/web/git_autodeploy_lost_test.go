package web

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
)

// lostRig is a Git auto-deploy stack whose records are in a folder that a
// restarted Brine reads again.
func lostRig(t *testing.T) (r *deployRig, push func(string), restart func()) {
	t.Helper()
	r = newDeployRig(t)
	r.handler.hosts = nil
	dir := t.TempDir()
	restart = func() {
		r.svc = hostdeploy.New(&localDir{host: r.host}, hostdeploy.NewStore(dir), nil)
		enableDeploys(t, r.handler, r.svc, true)
		r.handler.deploys.NoteAutoDeploy("g", deploys.AutoDeployStatus{})
	}
	restart()
	return r, gitAutoDeployStack(t, r), restart
}

// A request whose answer was lost, or that may have been sent, is never sent
// again: not by the next pass, not after a restart, and not when the host had
// declined the same commit before. A newer commit waits for it too.
func TestGitAutoDeployNeverSendsALostRequestAgain(t *testing.T) {
	for name, lose := range map[string]func(*deployHost){
		"no answer to the send": func(h *deployHost) { h.applyErr = status.Error(codes.Unavailable, "connection reset") },
		"lost part way":         func(h *deployHost) { h.noResult = true },
		"outcome unknown":       func(h *deployHost) { h.outcome = hostdeploy.OutcomeUnknown },
	} {
		for _, declinedFirst := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " after a decline"}[declinedFirst], func(t *testing.T) {
				r, push, restart := lostRig(t)
				ctx := context.Background()
				want := 1
				if declinedFirst {
					r.host.applyRefusal = &agentapi.Refusal{Reason: "stack_busy"}
					if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.Deploy.Sent {
						t.Fatalf("declined: %+v %v", out, err)
					}
					r.host.applyRefusal, want = nil, 2
				}
				lose(r.host)
				// The pass may report the loss as an error; what counts is the send.
				_, _ = r.handler.deploys.AutoDeployGit(ctx, "g")
				if r.host.applies != want {
					t.Fatalf("applies = %d", r.host.applies)
				}
				// The host answers again, and would take a request now.
				r.host.applyErr, r.host.noResult, r.host.outcome = nil, false, ""
				again := func(when string) {
					out, err := r.handler.deploys.AutoDeployGit(ctx, "g")
					if r.host.applies != want || out.Deploy.Sent {
						t.Fatalf("%s: sent again (applies %d): %+v %v", when, r.host.applies, out, err)
					}
					if !out.AlreadySent {
						t.Fatalf("%s: %+v %v", when, out, err)
					}
				}
				again("next pass")
				restart()
				again("after a restart")
				restart()
				again("after another restart")

				push("amends \"dill.pkl\"\n// newer\n")
				if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); r.host.applies != want || out.Deploy.Sent {
					t.Fatalf("newer commit while unanswered (applies %d): %+v %v", r.host.applies, out, err)
				}
			})
		}
	}
}

// A commit waiting to be sent again gives way to a newer one.
func TestGitAutoDeployReplacesAWaitingCommit(t *testing.T) {
	r, push, restart := lostRig(t)
	ctx := context.Background()
	r.host.applyRefusal = &agentapi.Refusal{Reason: "stack_busy"}
	first, err := r.handler.deploys.AutoDeployGit(ctx, "g")
	if err != nil || !first.Deploy.Sent {
		t.Fatalf("%+v %v", first, err)
	}
	push("amends \"dill.pkl\"\n// newer\n")
	restart()
	r.host.applyRefusal = nil
	next, err := r.handler.deploys.AutoDeployGit(ctx, "g")
	if err != nil || !next.Deploy.Sent || next.Commit == first.Commit || next.Deploy.Record.Revision != next.Commit || r.host.applies != 2 {
		t.Fatalf("newer: %+v %v (applies %d)", next, err, r.host.applies)
	}
	if out, err := r.handler.deploys.AutoDeployGit(ctx, "g"); err != nil || !out.AlreadySent || r.host.applies != 2 {
		t.Fatalf("after: %+v %v (applies %d)", out, err, r.host.applies)
	}
}
