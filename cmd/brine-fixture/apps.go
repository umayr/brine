package main

import (
	"strings"

	"github.com/umayr/brine/internal/engine"
)

// appContainers is the inventory of scenario "apps": a stack with several apps,
// one with one and one with only a published port.
func appContainers() []engine.ContainerInfo {
	app := func(id, stack, service, address string, ports ...string) engine.ContainerInfo {
		labels := map[string]string{"dill.stack": stack, "dill.service": service}
		if address != "" {
			labels["brine.address"] = address
		}
		return engine.ContainerInfo{ID: id + strings.Repeat("0", 32-len(id)), Name: stack + "-" + service, Image: "example/" + service + ":1",
			State: "running", Status: "Up 3 days", Ports: ports, Stack: stack, Labels: labels}
	}
	return []engine.ContainerInfo{
		app("a1", "media", "sonarr", "https://sonarr.example.test"),
		app("a2", "media", "radarr", "https://radarr.example.test"),
		app("a3", "media", "bazarr", "http://media.example.test:6767", "0.0.0.0:6767->6767/tcp"),
		app("a4", "media", "indexer", "", "0.0.0.0:9117->9117/tcp"),
		app("b1", "observability", "grafana", "grafana.example.test", "0.0.0.0:3000->3000/tcp"),
		app("c1", "homepage", "homepage", "", "0.0.0.0:8080->3000/tcp"),
	}
}
