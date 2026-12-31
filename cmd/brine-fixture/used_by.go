package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// usedByStack has files that services and a job bind, a module its recipe
// imports and a file that nothing names, for the line above a file's text.
const usedByStack = "monitoring"

// What the stand-in for pkl answers for it: the recipe, and what it imports.
const (
	usedByRecipe = `{"config":{"name":"monitoring","engine":"docker","services":{
"prometheus":{"image":"busybox","mounts":[{"type":"bind","source":"./prometheus.yml","target":"/etc/prometheus.yml"},{"type":"bind","source":"./rules.yml","target":"/etc/rules.yml"}]},
"grafana":{"image":"busybox","mounts":[{"type":"bind","source":"./rules.yml","target":"/etc/rules.yml"}]},
"alertmanager":{"image":"busybox","mounts":[{"type":"bind","source":"./alertmanager.yml","target":"/etc/am.yml"}]}},
"jobs":{"cleanup":{"image":"busybox","command":["true"],"mounts":[{"type":"bind","source":"./prometheus.yml","target":"/c"}]}}}}`
	usedByImports = `{"imports":{"file://%s/defaults.pkl":[]}}`
)

var usedByFiles = []struct{ name, content string }{
	{"defaults.pkl", "// shared settings\n"},
	{"prometheus.yml", "global:\n  evaluation_interval: 30s\n"},
	{"rules.yml", "groups: []\n"},
	{"alertmanager.yml", "route: {}\n"},
	{"old-rules.yml", "groups: []\n"},
}

func seedUsedBy(st *store.FSStore) error {
	made, err := st.Create(usedByStack, fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", usedByStack))
	if err != nil {
		return err
	}
	for _, f := range usedByFiles {
		if err := st.WriteEditorFile(made.ID, f.name, f.content); err != nil {
			return err
		}
	}
	return nil
}

// usedByAnswers has the stand-in for pkl at bin answer for the stack.
func usedByAnswers(bin string) error {
	if err := os.WriteFile(bin+".jobs-"+usedByStack, []byte(usedByRecipe), 0o600); err != nil {
		return err
	}
	// The stand-in's printf takes the copy's folder for the %s.
	return os.WriteFile(bin+".imports-"+usedByStack, []byte(usedByImports), 0o600)
}

// usedByContainers gives prometheus one container, grafana two and
// alertmanager none.
func usedByContainers() []engine.ContainerInfo {
	one := func(id, name, service string) engine.ContainerInfo {
		return engine.ContainerInfo{ID: id + strings.Repeat("0", 32-len(id)), Name: name, Image: "example/" + service + ":1",
			State: "running", Status: "Up 3 days", Stack: usedByStack, Labels: map[string]string{"dill.stack": usedByStack, "dill.service": service}}
	}
	return []engine.ContainerInfo{
		one("ab1", "monitoring-prometheus", "prometheus"),
		one("ab2", "monitoring-grafana-1", "grafana"),
		one("ab3", "monitoring-grafana-2", "grafana"),
	}
}
