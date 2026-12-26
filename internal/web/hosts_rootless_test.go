package web

import (
	"testing"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/hosts"
)

// A host on rootless Podman says so, and Edit pairs it again the same way.
func TestRootlessHostIsShownAndEditedAsRootless(t *testing.T) {
	t.Parallel()
	d := &agentapi.DescribeResponse{Access: agentapi.Access_ACCESS_DEPLOY, Engine: &agentapi.EngineInfo{Kind: agentapi.EngineKind_ENGINE_KIND_PODMAN, Version: "5.8.6", Id: "podman:x", Rootless: true}}
	v := buildHostView(hosts.Host{ID: "h1", Name: "box", Connected: true, Description: d})
	if v.Engine != "Podman 5.8.6, rootless" || v.EditEngine != "podman-rootless" {
		t.Fatalf("rootless: engine %q, edit %q", v.Engine, v.EditEngine)
	}
	d.Engine.Rootless = false
	v = buildHostView(hosts.Host{ID: "h1", Name: "box", Connected: true, Description: d})
	if v.Engine != "Podman 5.8.6" || v.EditEngine != "podman" {
		t.Fatalf("rootful: engine %q, edit %q", v.Engine, v.EditEngine)
	}
}
