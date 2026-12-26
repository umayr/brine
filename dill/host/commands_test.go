//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func commandsRecipe(command, job, save string) string {
	return fmt.Sprintf(`amends "../dill.pkl"
config {
  name = "app"
  services { ["web"] {
    image = "nginx:\(read("env:VERSION"))"
    command = List("serve", read("env:GREETING"))
    snapshot { image = "alpine:3.22"; save = List("sh", "-c", %q); restore = List("true"); keep { count = 1 } }
  } }
  jobs { ["backup"] {
    image = "alpine:3.22"
    trigger = "manual"
    environment { ["TOKEN"] = "synthetic-environment-secret" }
    command = List("sh", "-c", %s)
  } }
}
`, save, job) + command
}

func commandText(c host.PlanCommand) string {
	return fmt.Sprintf("%s%s %s %q > %q", c.Job, c.Service, c.Name, c.Before, c.After)
}

func commandTexts(plan host.Plan) (out []string) {
	for _, c := range plan.Commands {
		out = append(out, commandText(c))
	}
	return out
}

// A plan shows the commands of jobs and snapshot blocks that are not those last
// deployed or run, as written, as a service's own command is shown.
func TestPlanCommands(t *testing.T) {
	t.Parallel()
	job := `"echo one\necho " + read("env:GREETING")`
	r := newUpRig(t, commandsRecipe("", job, "tar one"), nil)
	r.vars["GREETING"] = "a-variable-value"
	plan := func() host.Plan {
		t.Helper()
		p, err := r.plan()
		if err != nil {
			t.Fatal(err, detailOf(err))
		}
		return p
	}
	want := func(p host.Plan, lines ...string) {
		t.Helper()
		if got := strings.Join(commandTexts(p), "\n"); got != strings.Join(lines, "\n") {
			t.Fatalf("commands:\n%s\nwant:\n%s", got, strings.Join(lines, "\n"))
		}
	}

	first := plan()
	want(first,
		`backup command "" > "sh -c echo one\necho a-variable-value"`,
		`web save "" > "sh -c tar one"`,
		`web restore "" > "true"`)
	// The variable shows as it does in the service's own command, and the job's
	// environment is nowhere.
	r.up()
	r.vars["GREETING"] = "another-value"
	changed := plan()
	whole, _ := json.Marshal([]host.Plan{first, changed})
	if strings.Contains(string(whole), "synthetic-environment-secret") {
		t.Fatal("an environment value is in the plan")
	}
	shown := ""
	for _, c := range changed.Changes {
		for _, f := range c.Fields {
			if f.Name == "command" {
				shown = f.After
			}
		}
	}
	if shown != "serve another-value" {
		t.Fatalf("the service's command: %q", shown)
	}
	want(changed, `backup command "sh -c echo one\necho a-variable-value" > "sh -c echo one\necho another-value"`)

	r.up()
	// An up records every job as deployed, run or not.
	want(plan())

	// A changed block, and a command too long to send whole.
	long := strings.Repeat("x", 2*host.MaxCommandBytes)
	r.write("app/main.pkl", commandsRecipe("", fmt.Sprintf("%q", long), "tar two"))
	p := plan()
	if len(p.Commands) != 2 || !p.Commands[0].Cut || len(p.Commands[0].After) != host.MaxCommandBytes || p.Commands[1].Cut {
		t.Fatalf("%+v", p.Commands)
	}
	if got := commandText(p.Commands[1]); got != `web save "sh -c tar one" > "sh -c tar two"` {
		t.Fatal(got)
	}

	// A job run shows that job's, and records them.
	request := r.request()
	request.Action, request.JobName, request.Timeout, request.Recipe.ShipBinds = host.Job, "backup", 0, false
	run, err := r.h.Plan(context.Background(), request)
	if err != nil || len(run.Commands) != 1 || run.Commands[0].Job != "backup" {
		t.Fatal(err, run.Commands)
	}
	res, err := r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: run.Digest}, nil)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, detailOf(err), res)
	}
	want(plan(), `web save "sh -c tar one" > "sh -c tar two"`)
}
