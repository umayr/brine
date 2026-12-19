package web

import (
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/store"
)

type engineAlignment struct {
	RuntimeEngine  string
	DeclaredEngine string
	Warning        string
	Blocked        bool
	// Host is set for a stack that deploys to a paired host, whose engine is the
	// one that counts. RuntimeEngine is then "unknown" until the host reports it.
	Host bool
}

func (a engineAlignment) HasWarning() bool {
	return a.Warning != ""
}

func (h *Handler) engineAlignmentFor(stack *store.Stack, files map[string]string) engineAlignment {
	alignment := engineAlignment{
		RuntimeEngine: h.engine,
	}
	if alignment.RuntimeEngine == "" {
		alignment.RuntimeEngine = "docker"
	}
	where := "Brine is connected to "
	if stack.Host != "" {
		alignment.Host = true
		alignment.RuntimeEngine = h.hostEngine(stack.Host)
		where = h.hostName(stack.Host) + " runs "
	}

	entrypoint := stack.Entrypoint
	if entrypoint == "" {
		entrypoint = "compose.pkl"
	}
	alignment.DeclaredEngine = pkl.DeclaredEngine(files[entrypoint])

	if alignment.RuntimeEngine != "unknown" && alignment.DeclaredEngine != "" && alignment.DeclaredEngine != alignment.RuntimeEngine {
		alignment.Warning = "This Pkl declares " + alignment.DeclaredEngine + ", but " + where + alignment.RuntimeEngine + "."
		alignment.Blocked = true
	}

	return alignment
}

// hostEngine is the engine a paired host last reported: "docker", "podman" or
// "unknown" when it has not reported one since Brine started.
func (h *Handler) hostEngine(id string) string {
	if h.hosts != nil {
		if host, ok := h.hosts.dir.Get(id); ok {
			switch host.Description.GetEngine().GetKind() {
			case agentapi.EngineKind_ENGINE_KIND_DOCKER:
				return "docker"
			case agentapi.EngineKind_ENGINE_KIND_PODMAN:
				return "podman"
			}
		}
	}
	return "unknown"
}
