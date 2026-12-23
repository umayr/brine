package web

import (
	"slices"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// A deploy's progress is plain words, says an error once and leaves no line for
// the bookkeeping. What Brine has no words for is shown as it came.
func TestDeployProgressIsPlainWords(t *testing.T) {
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
