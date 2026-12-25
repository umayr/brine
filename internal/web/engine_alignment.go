package web

import (
	"cmp"

	"github.com/umayr/brine/internal/deploys"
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

func (h *stackPages) engineAlignmentFor(stack *store.Stack, files map[string]string) engineAlignment {
	alignment := engineAlignment{
		RuntimeEngine: h.Engine,
	}
	alignment.RuntimeEngine = cmp.Or(alignment.RuntimeEngine, "docker")
	where := "Brine is connected to "
	if stack.Host != "" {
		alignment.Host = true
		alignment.RuntimeEngine = h.hostEngine(stack.Host)
		where = h.hostName(stack.Host) + " runs "
	}

	alignment.DeclaredEngine, alignment.Blocked = deploys.EngineMismatch(files[stack.EffectiveEntrypoint()], alignment.RuntimeEngine)
	if alignment.Blocked {
		alignment.Warning = "This Pkl declares " + alignment.DeclaredEngine + ", but " + where + alignment.RuntimeEngine + "."
	}

	return alignment
}

// hostEngine is the engine a paired host last reported: "docker", "podman" or
// "unknown" when it has not reported one since Brine started.
func (h *stackPages) hostEngine(id string) string {
	if h.fleet == nil {
		return "unknown"
	}
	host, _ := h.fleet.dir.Get(id)
	return deploys.EngineOf(host)
}
