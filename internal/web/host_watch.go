package web

import (
	"context"

	"github.com/umayr/brine/internal/fleet"
)

// HostWatcher is the background reader of paired hosts, or nil when paired
// hosts are not enabled. It reads through the same fleet as the pages. observe
// is told of each read, one at a time for a host; it may be nil.
func (h *Handler) HostWatcher(observe func(context.Context, fleet.HostRead)) *fleet.Watcher {
	if h.fleet == nil {
		return nil
	}
	return h.fleet.engines.Watcher(observe)
}
