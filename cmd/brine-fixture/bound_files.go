package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/store"
)

// boundStack is the stack of --synthetic-bound-files: deployed once, with bound
// files that were changed since.
const boundStack = "monitoring"

// boundDeployed is set once that deploy is done: a plan of the stack then
// changes its files.
var boundDeployed atomic.Bool

func boundLines(word string) string {
	var out strings.Builder
	for i := range 30 {
		fmt.Fprintf(&out, "- %s: %d\n", word, i)
	}
	return out.String()
}

// fixtureBoundFiles makes the stack, deploys it, and then saves changes to its
// files as the editor does.
func fixtureBoundFiles(ctx context.Context, st *store.FSStore, service *deploys.Service, versions *history.History) error {
	recipe := fmt.Sprintf("amends \"package://pkg.ushd.ca/dill@0.23.0#/dill.pkl\"\n\nname = %q\n\nengine = \"docker\"\n", boundStack)
	made, err := st.Create(boundStack, recipe)
	if err != nil {
		return err
	}
	for name, text := range map[string]string{
		"prometheus.yml": "global:\n  evaluation_interval: 30s\n\nrule_files:\n  - rules/*.yml\n\nscrape_configs:\n  - job_name: node\n    scrape_interval: 60s\n" +
			"    static_configs:\n      - targets: [node-exporter:9100]\n",
		"smtp.env":   "SMTP_PASSWORD=synthetic-before\n",
		"alerts.yml": boundLines("alert"),
	} {
		if err := st.WriteFile(made.ID, name, text); err != nil {
			return err
		}
	}
	out, err := service.Run(ctx, made.ID, "admin", hostdeploy.ActionUp, "", nil)
	if err != nil || !out.Record.Succeeded() {
		return errors.Join(err, errors.New("the stack with bound files was not deployed"))
	}
	boundDeployed.Store(true)
	saved := versions.Saving(ctx, made.ID, "admin", history.Browser)
	defer saved()
	for name, text := range map[string]string{
		"prometheus.yml": "global:\n  evaluation_interval: 30s\n\nrule_files:\n  - rules/*.yml\n\nscrape_configs:\n  - job_name: node\n    scrape_interval: 15s\n" +
			"    static_configs:\n      - targets: [node-exporter:9100, pi.example.com:9100]\n",
		"smtp.env":   "SMTP_PASSWORD=synthetic-after\n",
		"alerts.yml": boundLines("warning"),
		"disk.yml":   "groups:\n  - name: disk\n    rules:\n      - alert: DiskFull\n        expr: free < 0.1\n        for: 5m\n",
	} {
		if err := st.WriteFile(made.ID, name, text); err != nil {
			return err
		}
	}
	return nil
}

// boundPlan is what the synthetic agent plans for the stack's files.
func boundPlan() []*agentapi.PlannedChange {
	file := func(verb, name string) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: verb, Resource: &agentapi.DeployResource{Kind: "file", Name: name}}
	}
	restart := func(service, names string) *agentapi.PlannedChange {
		return &agentapi.PlannedChange{Verb: "restart", Detail: names, Fields: []*agentapi.PlannedField{{Name: "reason", After: "bound file changed"}},
			Resource: &agentapi.DeployResource{Kind: "container", Name: boundStack + "-" + service, Service: service}}
	}
	if !boundDeployed.Load() {
		return []*agentapi.PlannedChange{file("create", "prometheus.yml"), file("create", "smtp.env"), file("create", "alerts.yml")}
	}
	return []*agentapi.PlannedChange{
		file("update", "prometheus.yml"), file("create", "disk.yml"), file("update", "alerts.yml"), file("update", "smtp.env"),
		restart("prometheus", "prometheus.yml, disk.yml"), restart("alertmanager", "smtp.env"),
	}
}
