package web

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// A deploy's progress is plain words, says an error once and leaves no line for
// the bookkeeping. What Brine has no words for is shown as it came.
func TestDeployProgressIsPlainWords(t *testing.T) {
	t.Parallel()
	event := func(kind, resource, name, verb, detail string) *agentapi.DeployEvent {
		e := &agentapi.DeployEvent{Seq: 1, Kind: kind, Verb: verb, Detail: detail}
		if resource != "" {
			e.Resource = &agentapi.DeployResource{Kind: resource, Name: name, Service: "web"}
		}
		return e
	}
	var p progress
	var got []string
	for _, e := range []*agentapi.DeployEvent{
		event("operation_started", "", "", "", ""),
		event("resource_started", "image", "nginx:none", "pull", ""),
		event("resource_failed", "image", "nginx:none", "pull", "no such image"),
		event("resource_started", "container", "web", "recreate", ""),
		event("resource_waiting", "container", "web", "recreate", ""),
		event("resource_finished", "container", "web", "recreate", ""),
		event("resource_finished", "network", "n", "remove", "in use"),
		event("resource_started", "snapshot", "0123", "save", ""),
		event("resource_shrugged", "container", "web", "create", ""),
		event("operation_finished", "", "", "", "pull: no such image"),
	} {
		if line := p.line(e); line != "" {
			got = append(got, line)
		}
	}
	want := []string{
		"Pulling image nginx:none",
		"Pulling image nginx:none failed",
		"Recreating container web",
		"Waiting for container web",
		"Recreated container web",
		"Network n: in use",
		"Saving data of web",
		"1 resource_shrugged container/web create",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	// The result says both texts, so nothing is added; without one, each is.
	said := &agentapi.DeployResult{Detail: "pull: no such image"}
	if more := p.unsaid(said); len(more) != 0 {
		t.Fatalf("said twice: %q", more)
	}
	if more := p.unsaid(nil); !slices.Equal(more, []string{"Pulling image nginx:none failed: no such image", "pull: no such image"}) {
		t.Fatalf("lost: %q", more)
	}
}

// A failed pull is said once: in the result's sentence, not again in the
// progress or in the image's row.
func TestAFailedPullIsSaidOnce(t *testing.T) {
	t.Parallel()
	r, _ := newLocalDeployRig(t)
	const said = "pull access denied for example/none"
	r.host.Outcome, r.host.Reason, r.host.Detail = "failed", "image_unavailable", "pull image: "+said
	r.host.Resources = []*agentapi.ResourceResult{{Resource: &agentapi.DeployResource{Kind: "image", Name: "example/none"}, Verb: "pull", State: "failed", Reason: "image_unavailable", Detail: said}}
	id := requestID(t, r.plan(nil))
	progress := r.post("/web/stacks/local/web/host/apply", url.Values{"request": {id}}).Body.String()
	record := r.do("GET", "/web/stacks/local/web/host/status?request="+id, r.session, nil).Body.String()
	if strings.Contains(progress, said) || strings.Count(withoutBrief(record), said) != 1 {
		t.Fatalf("progress %q, record said it %d times:\n%s", progress, strings.Count(record, said), record)
	}
}
