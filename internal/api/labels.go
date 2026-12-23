package api

import (
	"net/http"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
)

// shown is list as r's role may read it: below deployer, without label values.
func shown(r *http.Request, list []engine.ContainerInfo) []engine.ContainerInfo {
	if auth.SeesValues(r) || list == nil {
		return list
	}
	out := make([]engine.ContainerInfo, len(list))
	for i, c := range list {
		out[i] = c.LabelNames()
	}
	return out
}

// shownOne is shown for one container.
func shownOne(r *http.Request, c *engine.ContainerInfo) *engine.ContainerInfo {
	if auth.SeesValues(r) || c == nil {
		return c
	}
	named := c.LabelNames()
	return &named
}
