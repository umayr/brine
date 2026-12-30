//go:build linux || darwin

package host_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func TestJobStartRecordsWhyAndByWhom(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cause, recorded host.JobRunCause
		actor           string
	}{
		"nothing said":     {recorded: host.JobRunByPerson},
		"a person":         {cause: host.JobRunByPerson, recorded: host.JobRunByPerson, actor: strings.Repeat("a", 200)},
		"a schedule":       {cause: host.JobRunBySchedule, recorded: host.JobRunBySchedule},
		"after a deploy":   {cause: host.JobRunAfterDeploy, recorded: host.JobRunAfterDeploy, actor: "made-up person"},
		"an actor, no why": {recorded: host.JobRunByPerson, actor: "made-up person"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startRig(t, startChainRecipe)
			request, err := r.planJob(host.JobStart, "report")
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			// No part of the review's digest.
			request.Cause, request.Actor = tc.cause, tc.actor
			if res, err := r.applyJob(request); err != nil {
				t.Fatal(err, detailOf(err), res)
			}
			for _, job := range startChain {
				run := r.onlyRun(job)
				cause, actor := host.JobRunAfterJob, ""
				if job == "report" {
					cause, actor = tc.recorded, tc.actor
				}
				if run.Cause != cause || run.Actor != actor {
					t.Fatalf("%s: %q by %q", job, run.Cause, run.Actor)
				}
			}
		})
	}
}

func TestCauseAndActorAreRefusedWhereTheyCannotBeRecorded(t *testing.T) {
	t.Parallel()
	r := startRig(t, startRecipe)
	refused := func(what string, request host.ApplyRequest) {
		t.Helper()
		_, err := r.h.Apply(context.Background(), request, nil)
		var failure *host.Error
		if !errors.As(err, &failure) || failure.Reason != host.ReasonInvalidRequest {
			t.Error(what, err, detailOf(err))
		}
		if _, err := r.h.Status(context.Background(), request.RequestID); !errors.As(err, &failure) || failure.Reason != host.ReasonNotFound {
			t.Error(what, "was journaled", err)
		}
	}
	of := func(action host.Action) host.ApplyRequest {
		request := r.request()
		request.Action = action
		return host.ApplyRequest{RequestID: newID(), Request: request, Digest: "d"}
	}
	for _, action := range []host.Action{host.Up, host.Stop, host.Start, host.Restart, host.Down, host.Remove, host.Teardown, host.Job, host.Recover, host.Save} {
		cause := of(action)
		cause.Cause = host.JobRunByPerson
		refused(string(action)+" with a cause", cause)
		actor := of(action)
		actor.Actor = "made-up person"
		refused(string(action)+" with an actor", actor)
	}
	for _, cause := range []host.JobRunCause{host.JobRunAfterJob, "another"} {
		request := of(host.JobStart)
		request.Cause = cause
		refused(string(cause), request)
	}
	long := of(host.JobStart)
	long.Actor = strings.Repeat("a", 201)
	refused("a long actor", long)
}
