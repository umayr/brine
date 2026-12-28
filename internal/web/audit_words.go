package web

import (
	"cmp"
	"log"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/audit"
)

// auditSays is an action in the words of its buttons: done, when Brine accepted
// the request, and do, when it did not or no result is recorded.
type auditSays struct{ done, do string }

// auditWords is what a line of the audit log says beside what the entry holds.
type auditWords struct {
	Words, Subject string
	Marks          []string // the options that the words do not already say
}

// inWords says each row's action and names what it was done to. The log, its
// export and the API keep the recorded values.
func (h *activityPages) inWords(rows []auditRow) {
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
		says, known := auditActions[row.Action]
		row.Marks = row.Options
		if row.Action == "stack.deploy" {
			// Every reviewed request is applied as a deploy; its option says which it was.
			if j := slices.IndexFunc(row.Options, func(o string) bool { _, ok := auditApplied[o]; return ok }); j >= 0 {
				says, row.Marks = auditApplied[row.Options[j]], slices.Delete(slices.Clone(row.Options), j, j+1)
			}
		}
		switch {
		case !known:
			row.Words = row.Action
		case row.Result == audit.ResultAccepted:
			row.Words = says.done
		default:
			row.Words = says.do
		}
		row.Subject = cmp.Or(row.Stack, row.Object)
		if strings.HasPrefix(row.Action, "group.") {
			row.Subject = cmp.Or(groups[row.Object], row.Subject)
		}
	}
}

// auditApplied are the words of an apply that was not a deploy.
var auditApplied = map[string]auditSays{
	"update":   {"Updated", "Update"},
	"start":    {"Started", "Start"},
	"stop":     {"Stopped", "Stop"},
	"restart":  {"Restarted", "Restart"},
	"down":     {"Took down", "Take down"},
	"teardown": {"Tore down", "Tear down"},
	"job":      {"Ran job of", "Run job of"},
	"recover":  {"Recovered", "Recover"},
}

var auditActions = map[string]auditSays{
	"agent.call":      {"Agent call", "Agent call"},
	"agents.settings": {"Changed agent settings", "Change agent settings"},

	"alert.destination.create": {"Added alert destination", "Add alert destination"},
	"alert.destination.delete": {"Deleted alert destination", "Delete alert destination"},
	"alert.destination.test":   {"Tested alert destination", "Test alert destination"},
	"alert.destination.update": {"Changed alert destination", "Change alert destination"},

	"audit.export":    {"Exported audit log", "Export audit log"},
	"audit.recovered": {"Set aside a torn entry", "Set aside a torn entry"},

	"auth.factor":          {"Confirmed second factor", "Confirm second factor"},
	"auth.login":           {"Signed in", "Sign in"},
	"auth.logout":          {"Signed out", "Sign out"},
	"auth.refused":         {"Read", "Read"},
	"auth.sso":             {"Signed in with provider", "Sign in with provider"},
	"second-factor.reset":  {"Reset second factor", "Reset second factor"},
	"second-factor.update": {"Changed second factor", "Change second factor"},
	"credentials.update":   {"Changed sign-in details", "Change sign-in details"},
	"token.create":         {"Created token", "Create token"},
	"token.default-days":   {"Changed token lifetime", "Change token lifetime"},
	"token.revoke":         {"Revoked token", "Revoke token"},

	"backup.destination.delete": {"Deleted backup destination", "Delete backup destination"},
	"backup.destination.save":   {"Saved backup destination", "Save backup destination"},
	"backup.run":                {"Ran backup", "Run backup"},

	"catalog.add":     {"Added catalog", "Add catalog"},
	"catalog.refresh": {"Refreshed catalog", "Refresh catalog"},
	"catalog.remove":  {"Removed catalog", "Remove catalog"},
	"compose.convert": {"Converted Compose file", "Convert Compose file"},

	"container.console": {"Opened console of", "Open console of"},
	"container.restart": {"Restarted container", "Restart container"},
	"container.start":   {"Started container", "Start container"},
	"container.stop":    {"Stopped container", "Stop container"},

	"draft.accept":  {"Accepted draft", "Accept draft"},
	"draft.discard": {"Discarded draft", "Discard draft"},
	"draft.review":  {"Reviewed draft", "Review draft"},

	"files.settings":        {"Changed file access", "Change file access"},
	"git.credential.check":  {"Checked Git fingerprint", "Check Git fingerprint"},
	"git.credential.delete": {"Deleted Git credential", "Delete Git credential"},
	"git.credential.save":   {"Saved Git credential", "Save Git credential"},
	"git.defaults.save":     {"Saved Git defaults", "Save Git defaults"},

	"group.create":      {"Created group", "Create group"},
	"group.delete":      {"Deleted group", "Delete group"},
	"group.update":      {"Changed group", "Change group"},
	"group.update-rule": {"Changed update rule of group", "Change update rule of group"},

	"host.join.create":     {"Created join command", "Create join command"},
	"host.revoke":          {"Removed host", "Remove host"},
	"host.upgrade":         {"Upgraded host", "Upgrade host"},
	"host.upgrade.request": {"Asked to upgrade host", "Ask to upgrade host"},
	"limits.set":           {"Changed limits", "Change limits"},

	"image.pull":          {"Pulled image", "Pull image"},
	"image.remove":        {"Removed image", "Remove image"},
	"image.remove_unused": {"Removed unused images", "Remove unused images"},

	"metrics-history.clear": {"Cleared metrics history", "Clear metrics history"},
	"metrics-history.keep":  {"Changed metrics history", "Change metrics history"},
	"network.create":        {"Created network", "Create network"},
	"network.remove":        {"Removed network", "Remove network"},

	"person.disable":        {"Disabled person", "Disable person"},
	"person.enable":         {"Enabled person", "Enable person"},
	"person.remove":         {"Removed person", "Remove person"},
	"person.remove_waiting": {"Removed waiting person", "Remove waiting person"},
	"person.role":           {"Changed role", "Change role"},

	"registry.login.delete": {"Deleted registry login", "Delete registry login"},
	"registry.login.save":   {"Saved registry login", "Save registry login"},
	"registry.login.test":   {"Tested registry login", "Test registry login"},
	"reliability.set":       {"Changed reliability settings", "Change reliability settings"},

	"repository.changes.set":   {"Changed how changes are saved for repository", "Change how changes are saved for repository"},
	"repository.connect":       {"Connected repository", "Connect repository"},
	"repository.place.review":  {"Reviewed place in repository", "Review place in repository"},
	"repository.place.set":     {"Changed place in repository", "Change place in repository"},
	"repository.remove":        {"Removed repository", "Remove repository"},
	"repository.stack.compare": {"Compared with repository", "Compare with repository"},
	"repository.stack.switch":  {"Switched to repository", "Switch to repository"},
	"repository.stacks.add":    {"Added stacks from repository", "Add stacks from repository"},
	"repository.sync":          {"Synced repository", "Sync repository"},

	"request.unmapped":  {"Unlisted request", "Unlisted request"},
	"request.unmatched": {"Request to no page", "Request to no page"},
	"static.request":    {"Request to a static file", "Request to a static file"},

	"run.delete": {"Deleted run", "Delete run"},
	"run.plan":   {"Planned run", "Plan run"},
	"run.save":   {"Saved run", "Save run"},
	"run.start":  {"Started run", "Start run"},

	"settings.brought-in":    {"Changed settings of apps brought in", "Change settings of apps brought in"},
	"settings.image-updates": {"Changed update checks", "Change update checks"},
	"settings.network_range": {"Changed network range", "Change network range"},
	"settings.switch":        {"Changed setting", "Change setting"},

	"snippet.create": {"Created building block", "Create building block"},
	"snippet.delete": {"Deleted building block", "Delete building block"},
	"snippet.update": {"Saved building block", "Save building block"},

	"stack.approval.off":         {"Turned off approval for", "Turn off approval for"},
	"stack.approval.on":          {"Turned on approval for", "Turn on approval for"},
	"stack.auto_rollback.set":    {"Changed automatic rollback of", "Change automatic rollback of"},
	"stack.backup.destination":   {"Changed backup destination of", "Change backup destination of"},
	"stack.backup.remove":        {"Removed backup schedule of", "Remove backup schedule of"},
	"stack.backup.run":           {"Backed up", "Back up"},
	"stack.backup.schedule":      {"Scheduled backups of", "Schedule backups of"},
	"stack.change.discard":       {"Discarded change of", "Discard change of"},
	"stack.change.file.delete":   {"Deleted file in change of", "Delete file in change of"},
	"stack.change.file.write":    {"Saved file in change of", "Save file in change of"},
	"stack.change.keep":          {"Kept change of", "Keep change of"},
	"stack.change.push":          {"Pushed change of", "Push change of"},
	"stack.create":               {"Created", "Create"},
	"stack.create.git":           {"Created from Git", "Create from Git"},
	"stack.data.download":        {"Downloaded data of", "Download data of"},
	"stack.data.list":            {"Listed data of", "List data of"},
	"stack.data.view":            {"Viewed data of", "View data of"},
	"stack.data_accept":          {"Accepted data of", "Accept data of"},
	"stack.data_restore":         {"Restored data of", "Restore data of"},
	"stack.delete":               {"Deleted", "Delete"},
	"stack.deploy":               {"Deployed", "Deploy"},
	"stack.down":                 {"Took down", "Take down"},
	"stack.entrypoint":           {"Changed entrypoint of", "Change entrypoint of"},
	"stack.file.create":          {"Added file to", "Add file to"},
	"stack.file.delete":          {"Deleted file of", "Delete file of"},
	"stack.file.upload":          {"Uploaded file to", "Upload file to"},
	"stack.file.write":           {"Saved file of", "Save file of"},
	"stack.format":               {"Formatted", "Format"},
	"stack.git.pull":             {"Pulled", "Pull"},
	"stack.git.push":             {"Pushed", "Push"},
	"stack.git.remote.review":    {"Reviewed Git remote of", "Review Git remote of"},
	"stack.git.remote.use":       {"Changed Git remote of", "Change Git remote of"},
	"stack.git.source":           {"Changed Git source of", "Change Git source of"},
	"stack.history.clear":        {"Cleared history of", "Clear history of"},
	"stack.host_acknowledge":     {"Unblocked", "Unblock"},
	"stack.host_cancel":          {"Cancelled request of", "Cancel request of"},
	"stack.host_discard":         {"Discarded plan of", "Discard plan of"},
	"stack.host_fence":           {"Marked as not received", "Mark as not received"},
	"stack.host_plan":            {"Planned", "Plan"},
	"stack.host_target":          {"Set target of", "Set target of"},
	"stack.host_update_pull":     {"Pulled update of", "Pull update of"},
	"stack.image.version":        {"Changed image version of", "Change image version of"},
	"stack.job":                  {"Ran job of", "Run job of"},
	"stack.logs.save":            {"Saved logs of", "Save logs of"},
	"stack.managed-secrets.bind": {"Changed managed secrets of", "Change managed secrets of"},
	"stack.managed-secrets.type": {"Saved managed secret", "Save managed secret"},
	"stack.recipe.accept":        {"Accepted new recipe for", "Accept new recipe for"},
	"stack.recipe.review":        {"Reviewed new recipe for", "Review new recipe for"},
	"stack.recipe.skip":          {"Skipped new recipe for", "Skip new recipe for"},
	"stack.recover":              {"Recovered", "Recover"},
	"stack.reliability.set":      {"Changed reliability of", "Change reliability of"},
	"stack.restart":              {"Restarted", "Restart"},
	"stack.restore":              {"Restored", "Restore"},
	"stack.start":                {"Started", "Start"},
	"stack.stop":                 {"Stopped", "Stop"},
	"stack.teardown":             {"Tore down", "Tear down"},
	"stack.update":               {"Saved", "Save"},
	"stack.update-rule.off":      {"Turned off update rule of", "Turn off update rule of"},
	"stack.update-rule.set":      {"Changed update rule of", "Change update rule of"},
	"stack.updates.check":        {"Checked updates of", "Check updates of"},
	"stack.validate":             {"Checked", "Check"},

	"stack.move.review":      {"Reviewed move of", "Review move of"},
	"stack.move.start":       {"Started move of", "Start move of"},
	"stack.move.cancel":      {"Cancelled move of", "Cancel move of"},
	"stack.move.continue":    {"Continued move of", "Continue move of"},
	"stack.move.return":      {"Moved back", "Move back"},
	"stack.move.unmark":      {"Unmarked", "Unmark"},
	"stack.move.survey":      {"Surveyed for move", "Survey for move"},
	"stack.move.check":       {"Checked for move", "Check for move"},
	"stack.move.down":        {"Took down old copy of", "Take down old copy of"},
	"stack.move.mark":        {"Marked old copy of", "Mark old copy of"},
	"stack.move.copy":        {"Copied data of", "Copy data of"},
	"stack.move.switch":      {"Switched to new copy of", "Switch to new copy of"},
	"stack.move.finish":      {"Finished move of", "Finish move of"},
	"stack.move.back_down":   {"Took down new copy of", "Take down new copy of"},
	"stack.move.back_mark":   {"Marked new copy of", "Mark new copy of"},
	"stack.move.back_switch": {"Switched back to old copy of", "Switch back to old copy of"},
	"stack.move.back_open":   {"Opened old copy of", "Open old copy of"},
	"stack.move.back_undo":   {"Cancelled return of", "Cancel return of"},
	"stack.move.clean_up":    {"Cleaned up after move of", "Clean up after move of"},

	"variables.update": {"Changed variables", "Change variables"},

	"webhook.delivery.redeliver": {"Redelivered webhook", "Redeliver webhook"},
	"webhook.endpoint.create":    {"Created webhook endpoint", "Create webhook endpoint"},
	"webhook.endpoint.delete":    {"Deleted webhook endpoint", "Delete webhook endpoint"},
	"webhook.endpoint.rotate":    {"Rotated secret of webhook endpoint", "Rotate secret of webhook endpoint"},
	"webhook.endpoint.test":      {"Tested webhook endpoint", "Test webhook endpoint"},
	"webhook.endpoint.update":    {"Changed webhook endpoint", "Change webhook endpoint"},
	"webhook.ingress":            {"Received webhook", "Receive webhook"},
	"webhook.request.resolve":    {"Resolved webhook request", "Resolve webhook request"},
	"webhook.trigger.create":     {"Created trigger", "Create trigger"},
	"webhook.trigger.delete":     {"Deleted trigger", "Delete trigger"},
	"webhook.trigger.rotate":     {"Rotated secret of trigger", "Rotate secret of trigger"},
	"webhook.trigger.update":     {"Changed trigger", "Change trigger"},
}
