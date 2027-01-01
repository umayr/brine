package web

import (
	"cmp"
	"context"
	"log"
	"slices"
	"strings"
)

// auditWords is what a line of the audit log says beside what the entry holds.
type auditWords struct {
	Words, Subject string
	Marks          []string // the options that the words do not already say
}

// inWords says each row's action and names what it was done to. The log, its
// export and the API keep the recorded values.
func (h *activityPages) inWords(ctx context.Context, rows []auditRow) {
	var hosts map[string]string // read when a row needs it
	groups := map[string]string{}
	if h.Groups != nil {
		all, err := h.Groups.List()
		if err != nil {
			log.Printf("group names of the audit log: %v", err) // the lines show the IDs
		}
		for _, g := range all {
			groups[g.ID] = g.Name
		}
	}
	for i := range rows {
		row := &rows[i]
		says := auditActions[row.Action]
		row.Marks = row.Options
		if row.Action == "stack.deploy" {
			// Every reviewed request is applied as a deploy; its option says which it was.
			if j := slices.IndexFunc(row.Options, func(o string) bool { _, ok := auditApplied[o]; return ok }); j >= 0 {
				says, row.Marks = auditApplied[row.Options[j]], slices.Delete(slices.Clone(row.Options), j, j+1)
			}
		}
		row.Words = cmp.Or(says, row.Action)
		row.Subject = cmp.Or(row.Stack, row.Object)
		if strings.HasPrefix(row.Action, "group.") {
			row.Subject = cmp.Or(groups[row.Object], row.Subject)
		}
		// A host shows its ID once it is gone. Brine's own has its name already.
		name := row.Host
		if name != "" && !row.NoHost {
			if hosts == nil {
				hosts = h.hostNames(ctx)
			}
			name = hosts[row.Host]
		}
		if strings.HasPrefix(row.Action, "host.") && row.Host != "" { // the subject is the host
			row.Subject = cmp.Or(name, row.Object, row.Host)
			row.NoHost = true
		}
		row.Host = cmp.Or(name, row.Host)
	}
}

// auditApplied are the words of an apply that was not a deploy.
var auditApplied = map[string]string{
	"update":   "Update",
	"start":    "Start",
	"stop":     "Stop",
	"restart":  "Restart",
	"down":     "Take down",
	"teardown": "Tear down",
	"job":      "Run job of",
	"recover":  "Recover",

	"job_start": "Run job of",
}

// auditActions are the actions in the words of their buttons. They say what was
// asked, not that it was done: an accepted deploy can still fail.
var auditActions = map[string]string{
	"agent.call":      "Agent call",
	"agents.settings": "Change agent settings",

	"alert.destination.create": "Add alert destination",
	"alert.destination.delete": "Delete alert destination",
	"alert.destination.test":   "Test alert destination",
	"alert.destination.update": "Change alert destination",

	"attention.hide":  "Change hiding of",
	"audit.export":    "Export audit log",
	"audit.recovered": "Set aside a torn entry",

	"auth.factor":          "Confirm second factor",
	"auth.login":           "Sign in",
	"auth.logout":          "Sign out",
	"auth.refused":         "Read",
	"auth.sso":             "Sign in with provider",
	"second-factor.reset":  "Reset second factor",
	"second-factor.update": "Change second factor",
	"credentials.update":   "Change sign-in details",
	"token.create":         "Create token",
	"token.default-days":   "Change token lifetime",
	"token.revoke":         "Revoke token",

	"backup.destination.delete": "Delete backup destination",
	"backup.destination.save":   "Save backup destination",
	"backup.run":                "Run backup",

	"catalog.add":     "Add catalog",
	"catalog.refresh": "Refresh catalog",
	"catalog.remove":  "Remove catalog",
	"compose.convert": "Convert Compose file",

	"container.console": "Open console of",
	"container.restart": "Restart container",
	"container.start":   "Start container",
	"container.stop":    "Stop container",

	"draft.accept":   "Accept draft",
	"draft.discard":  "Discard draft",
	"draft.propose":  "Propose change",
	"draft.check":    "Check proposal",
	"draft.withdraw": "Take back proposal",
	"draft.review":   "Review draft",

	"files.settings":        "Change file access",
	"foundations.set":       "Change foundations",
	"git.credential.check":  "Check Git fingerprint",
	"git.credential.delete": "Delete Git credential",
	"git.credential.save":   "Save Git credential",
	"git.defaults.save":     "Save Git defaults",

	"group.create":      "Create group",
	"group.delete":      "Delete group",
	"group.update":      "Change group",
	"group.update-rule": "Change update rule of group",

	"host.bring-back":      "Bring back stacks",
	"host.join.create":     "Create join command",
	"host.rename":          "Rename host",
	"host.revoke":          "Remove host",
	"host.stop-all":        "Stop all stacks",
	"host.upgrade":         "Upgrade host",
	"host.upgrade.request": "Ask to upgrade host",

	"host.maintenance.dismiss": "Dismiss maintenance",
	"host.maintenance.stop":    "Stop maintenance work",
	"limits.set":               "Change limits",

	"image.pull":          "Pull image",
	"image.remove":        "Remove image",
	"image.remove_unused": "Remove unused images",

	"metrics-history.clear": "Clear metrics history",
	"metrics-history.keep":  "Change metrics history",
	"time-zone.set":         "Set time zone",
	"time-zone.clear":       "Clear time zone",
	"network.create":        "Create network",
	"network.remove":        "Remove network",

	"person.disable":        "Disable person",
	"person.enable":         "Enable person",
	"person.remove":         "Remove person",
	"person.remove_waiting": "Remove waiting person",
	"person.role":           "Change role",
	"person.access":         "Change access",

	"registry.login.delete": "Delete registry login",
	"registry.login.save":   "Save registry login",
	"registry.login.test":   "Test registry login",
	"reliability.set":       "Change reliability settings",

	"repository.changes.set":   "Change how changes are saved for repository",
	"repository.connect":       "Connect repository",
	"repository.place.review":  "Review place in repository",
	"repository.place.set":     "Change place in repository",
	"repository.remove":        "Remove repository",
	"repository.stack.compare": "Compare with repository",
	"repository.stack.switch":  "Switch to repository",
	"repository.stacks.add":    "Add stacks from repository",
	"repository.sync":          "Sync repository",

	"request.unmapped":  "Unlisted request",
	"request.unmatched": "Request to no page",
	"static.request":    "Request to a static file",

	"routine.continue":       "Continue routine",
	"routine.delete":         "Delete routine",
	"routine.plan":           "Plan routine",
	"routine.save":           "Save routine",
	"routine.start":          "Run routine",
	"routine.stop":           "Stop routine",
	"routine.answer":         "Answer routine",
	"routine.webhook.add":    "Add routine webhook",
	"routine.webhook.remove": "Remove routine webhook",

	"settings.brought-in":    "Change settings of apps brought in",
	"settings.image-updates": "Change update checks",
	"settings.network_range": "Change network range",
	"settings.switch":        "Change setting",

	"secret.provider.remove": "Remove secret provider",
	"secret.provider.save":   "Save secret provider",

	"snippet.create": "Create building block",
	"snippet.delete": "Delete building block",
	"snippet.update": "Save building block",

	"stack.approval.off":         "Turn off approval for",
	"stack.approval.on":          "Turn on approval for",
	"stack.auto_rollback.set":    "Change automatic rollback of",
	"stack.backup.destination":   "Change backup destination of",
	"stack.backup.job":           "Choose the backup job of",
	"stack.backup.run":           "Back up",
	"stack.change.discard":       "Discard change of",
	"stack.change.file.delete":   "Delete file in change of",
	"stack.change.file.write":    "Save file in change of",
	"stack.change.keep":          "Keep change of",
	"stack.change.push":          "Push change of",
	"stack.create":               "Create",
	"stack.create.git":           "Create from Git",
	"stack.clone":                "Clone or fetch",
	"stack.data.download":        "Download data of",
	"stack.data.list":            "List data of",
	"stack.data.view":            "View data of",
	"stack.data_accept":          "Accept data of",
	"stack.data_restore":         "Restore data of",
	"stack.delete":               "Delete",
	"stack.deploy":               "Deploy",
	"stack.diff":                 "Compare files with",
	"stack.down":                 "Take down",
	"stack.entrypoint":           "Change entrypoint of",
	"stack.file.create":          "Add file to",
	"stack.file.delete":          "Delete file",
	"stack.file.upload":          "Upload file to",
	"stack.file.write":           "Save file",
	"stack.format":               "Format",
	"stack.git.pull":             "Pull",
	"stack.git.push":             "Push",
	"stack.git.remote.review":    "Review Git remote of",
	"stack.git.remote.use":       "Change Git remote of",
	"stack.git.source":           "Change Git source of",
	"stack.history.clear":        "Clear history of",
	"stack.host_acknowledge":     "Unblock",
	"stack.host_cancel":          "Cancel request of",
	"stack.host_discard":         "Discard plan of",
	"stack.host_fence":           "Mark as not received",
	"stack.host_plan":            "Plan",
	"stack.host_target":          "Set target of",
	"stack.host_update_pull":     "Pull update of",
	"stack.image.version":        "Change image version of",
	"stack.job":                  "Run job of",
	"stack.job.stop":             "Stop job run of",
	"stack.job.pause":            "Pause job of",
	"stack.job.resume":           "Resume job of",
	"stack.save.pause":           "Pause save of",
	"stack.save.resume":          "Resume save of",
	"stack.wait.cancel":          "Cancel wait of",
	"stack.logs.save":            "Save logs of",
	"stack.managed-secrets.bind": "Change managed secrets of",
	"stack.managed-secrets.type": "Save managed secret",
	"stack.recipe.accept":        "Accept new recipe for",
	"stack.recipe.review":        "Review new recipe for",
	"stack.recipe.skip":          "Skip new recipe for",
	"stack.recover":              "Recover",
	"stack.reliability.set":      "Change reliability of",
	"stack.remove_kept":          "Remove kept containers of",
	"stack.restart":              "Restart",
	"stack.restore":              "Restore",
	"stack.start":                "Start",
	"stack.stop":                 "Stop",
	"stack.teardown":             "Tear down",
	"stack.update":               "Save",
	"stack.update-rule.off":      "Turn off update rule of",
	"stack.update-rule.set":      "Change update rule of",
	"stack.updates.check":        "Check updates of",
	"stack.validate":             "Check",

	"stack.move.review":      "Review move of",
	"stack.move.start":       "Start move of",
	"stack.move.cancel":      "Cancel move of",
	"stack.move.continue":    "Continue move of",
	"stack.move.return":      "Move back",
	"stack.move.unmark":      "Unmark",
	"stack.move.survey":      "Survey for move",
	"stack.move.check":       "Check for move",
	"stack.move.down":        "Take down old copy of",
	"stack.move.mark":        "Mark old copy of",
	"stack.move.copy":        "Copy data of",
	"stack.move.switch":      "Switch to new copy of",
	"stack.move.finish":      "Finish move of",
	"stack.move.back_down":   "Take down new copy of",
	"stack.move.back_mark":   "Mark new copy of",
	"stack.move.back_switch": "Switch back to old copy of",
	"stack.move.back_open":   "Open old copy of",
	"stack.move.back_undo":   "Cancel return of",
	"stack.move.clean_up":    "Clean up after move of",

	"variables.update": "Change variables",

	"webhook.delivery.redeliver": "Redeliver webhook",
	"webhook.endpoint.create":    "Create webhook endpoint",
	"webhook.endpoint.delete":    "Delete webhook endpoint",
	"webhook.endpoint.rotate":    "Rotate secret of webhook endpoint",
	"webhook.endpoint.test":      "Test webhook endpoint",
	"webhook.endpoint.update":    "Change webhook endpoint",
	"webhook.ingress":            "Receive webhook",
	"webhook.request.resolve":    "Resolve webhook request",
	"webhook.trigger.create":     "Create trigger",
	"webhook.trigger.delete":     "Delete trigger",
	"webhook.trigger.rotate":     "Rotate secret of trigger",
	"webhook.trigger.update":     "Change trigger",
}
