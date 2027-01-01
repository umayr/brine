package audit

// AgentCall is the action of everything a token for agents does.
const AgentCall = "agent.call"

// Rule names the action recorded for one state-changing route and which route
// parameters identify the object it acts on.
type Rule struct {
	Action string
	Object []string // route parameter names joined with "/" to form the object
}

// Routes is the explicit route to action table, keyed "METHOD pattern" where the
// pattern is the chi route pattern without a trailing slash. Requests handled
// before routing (authentication pages) are keyed by literal path.
//
// Every state-changing route registered by the server must appear here;
// TestEveryMutatingRouteIsAudited in internal/server fails otherwise, so a new
// route cannot silently skip auditing. A route that is missing is still
// recorded, as Unmapped.
var Routes = map[string]Rule{
	// Authentication and sessions.
	"POST /login":                  {"auth.login", nil},
	"POST /login/factor":           {"auth.factor", nil},
	"POST /logout":                 {"auth.logout", nil},
	"POST /settings/second-factor": {"second-factor.update", nil},
	"POST /settings/general":       {"credentials.update", nil},
	"POST /settings/tokens":        {"token.create", nil},
	"POST /settings/tokens/revoke": {"token.revoke", nil},
	"POST /settings/tokens/days":   {"token.default-days", nil},

	// Agents. The object is the tool, which the handler notes: what a call holds
	// is never recorded.
	"POST /mcp":                                {AgentCall, nil},
	"GET /api/agent/attention":                 {AgentCall, nil},
	"GET /api/agent/stacks":                    {AgentCall, nil},
	"GET /api/agent/stacks/{host}/{name}":      {AgentCall, nil},
	"GET /api/agent/stacks/{host}/{name}/logs": {AgentCall, nil},
	"POST /api/agent/check":                    {AgentCall, nil},
	"GET /api/agent/drafts":                    {AgentCall, nil},
	"POST /api/agent/drafts":                   {AgentCall, nil},
	"GET /api/agent/drafts/{id}":               {AgentCall, nil},
	"PUT /api/agent/drafts/{id}":               {AgentCall, nil},
	"DELETE /api/agent/drafts/{id}":            {AgentCall, nil},
	"POST /api/agent/drafts/{id}/plan":         {AgentCall, nil},
	"DELETE /mcp":                              {AgentCall, nil},
	"POST /settings/agents":                    {"agents.settings", nil},
	"POST /drafts/{id}/review":                 {"draft.review", []string{"id"}},
	"POST /drafts/{id}/accept":                 {"draft.accept", []string{"id"}},
	"POST /drafts/{id}/discard":                {"draft.discard", []string{"id"}},
	// A person's own proposed change to a stack's files.
	"POST /web/stacks/{host}/{name}/propose":          {"draft.propose", []string{"name"}},
	"POST /web/stacks/{host}/{name}/propose/check":    {"draft.check", []string{"name"}},
	"POST /web/stacks/{host}/{name}/propose/withdraw": {"draft.withdraw", []string{"name"}},

	// Looking into a stack's data. The object of a view or a download is the
	// place and the path, which the handler notes.
	"POST /settings/files":                         {"files.settings", nil},
	"POST /web/stacks/{host}/{name}/data":          {"stack.data.list", []string{"name"}},
	"POST /web/stacks/{host}/{name}/data/view":     {"stack.data.view", nil},
	"POST /web/stacks/{host}/{name}/data/download": {"stack.data.download", nil},
	// A clone or a fetch with Git, and a push. Each is recorded once: a clone or a
	// fetch at its first request, a push where it is taken; see the handlers.
	"GET /git/{host}/{name}.git/info/refs":         {"stack.clone", []string{"name"}},
	"POST /git/{host}/{name}.git/git-upload-pack":  {"stack.clone", []string{"name"}},
	"POST /git/{host}/{name}.git/git-receive-pack": {"stack.update", []string{"name"}},

	// People who signed in through the provider.
	"POST /settings/people/role":           {"person.role", nil},
	"POST /settings/people/access":         {"person.access", nil},
	"POST /settings/people/disable":        {"person.disable", nil},
	"POST /settings/people/enable":         {"person.enable", nil},
	"POST /settings/people/remove":         {"person.remove", nil},
	"POST /settings/people/remove-waiting": {"person.remove_waiting", nil},

	// Logs saved as a file.
	"POST /web/stacks/{host}/{name}/logs/save": {"stack.logs.save", []string{"name"}},

	// Checks for newer images.
	"POST /settings/updates":                         {"settings.image-updates", nil},
	"POST /settings/general/brought-in":              {"settings.brought-in", nil},
	"POST /web/stacks/{host}/{name}/updates":         {"stack.updates.check", []string{"name"}},
	"POST /web/stacks/{host}/{name}/version":         {"stack.image.version", []string{"name"}},
	"POST /stacks/{host}/{name}/restore":             {"stack.restore", []string{"name"}},
	"POST /web/stacks/{host}/{name}/versions/clear":  {"stack.history.clear", []string{"name"}},
	"POST /stacks/{host}/{name}/recipe":              {"stack.recipe.review", []string{"name"}},
	"POST /stacks/{host}/{name}/recipe/accept":       {"stack.recipe.accept", []string{"name"}},
	"POST /stacks/{host}/{name}/recipe/skip":         {"stack.recipe.skip", []string{"name"}},
	"POST /api/stacks/{host}/{name}/updates":         {"stack.updates.check", []string{"name"}},
	"POST /web/stacks/{host}/{name}/update-rule":     {"stack.update-rule.set", []string{"name"}},
	"POST /web/stacks/{host}/{name}/update-rule/off": {"stack.update-rule.off", []string{"name"}},
	"POST /web/stacks/{host}/{name}/reliability":     {"stack.reliability.set", []string{"name"}},
	"PUT /api/stacks/{host}/{name}/update-rule":      {"stack.update-rule.set", []string{"name"}},
	"DELETE /api/stacks/{host}/{name}/update-rule":   {"stack.update-rule.off", []string{"name"}},

	// A message of Needs attention hidden or shown, which the handler names.
	"POST /web/attention/hidden": {"attention.hide", nil},

	// Backup.
	"POST /api/backup":                          {"backup.run", nil},
	"POST /settings/backup/run":                 {"backup.run", nil},
	"POST /settings/backup/destinations":        {"backup.destination.save", nil},
	"POST /settings/backup/destinations/delete": {"backup.destination.delete", nil},

	// Metrics history: an owner clears samples older than an age, or sets one.
	"POST /settings/switches/{name}":       {"settings.switch", []string{"name"}},
	"POST /settings/metrics-history/keep":  {"metrics-history.keep", nil},
	"POST /api/metrics-history/clear":      {"metrics-history.clear", nil},
	"POST /settings/metrics-history/clear": {"metrics-history.clear", nil},

	// Stacks: REST API.
	"POST /api/compose":    {"compose.convert", nil},
	"POST /api/stacks":     {"stack.create", nil},
	"POST /api/stacks/git": {"stack.create.git", nil},

	// Connected repositories.
	"POST /api/repositories":                                    {"repository.connect", nil},
	"DELETE /api/repositories/{id}":                             {"repository.remove", []string{"id"}},
	"POST /api/repositories/{id}/sync":                          {"repository.sync", []string{"id"}},
	"POST /api/repositories/{id}/stacks":                        {"repository.stacks.add", []string{"id"}},
	"POST /api/repositories/{id}/switch":                        {"repository.stack.switch", []string{"id"}},
	"POST /api/repositories/{id}/place/review":                  {"repository.place.review", []string{"id"}},
	"POST /api/repositories/{id}/place":                         {"repository.place.set", []string{"id"}},
	"POST /web/repositories/{id}/place/review":                  {"repository.place.review", []string{"id"}},
	"POST /web/repositories/{id}/place":                         {"repository.place.set", []string{"id"}},
	"POST /web/repositories":                                    {"repository.connect", nil},
	"POST /web/repositories/{id}/remove":                        {"repository.remove", []string{"id"}},
	"POST /web/repositories/{id}/sync":                          {"repository.sync", []string{"id"}},
	"POST /web/repositories/{id}/stacks":                        {"repository.stacks.add", []string{"id"}},
	"POST /web/repositories/{id}/switch":                        {"repository.stack.compare", []string{"id"}},
	"POST /web/repositories/{id}/switch/apply":                  {"repository.stack.switch", []string{"id"}},
	"POST /web/repositories/{id}/changes":                       {"repository.changes.set", []string{"id"}},
	"PUT /api/repositories/{id}/changes":                        {"repository.changes.set", []string{"id"}},
	"POST /api/catalog/stacks":                                  {"stack.create", nil},
	"POST /web/catalog/{source}/{app}":                          {"stack.create", []string{"source", "app"}},
	"POST /settings/catalogs":                                   {"catalog.add", nil},
	"POST /settings/catalogs/{id}/refresh":                      {"catalog.refresh", []string{"id"}},
	"POST /settings/catalogs/{id}/remove":                       {"catalog.remove", []string{"id"}},
	"PUT /api/stacks/{host}/{name}":                             {"stack.update", []string{"name"}},
	"DELETE /api/stacks/{host}/{name}":                          {"stack.delete", []string{"name"}},
	"POST /api/stacks/{host}/{name}/up":                         {"stack.deploy", []string{"name"}},
	"POST /api/stacks/{host}/{name}/update":                     {"stack.deploy", []string{"name"}},
	"POST /api/stacks/{host}/{name}/update/pull":                {"stack.host_update_pull", []string{"name"}},
	"POST /api/stacks/{host}/{name}/down":                       {"stack.down", []string{"name"}},
	"POST /api/stacks/{host}/{name}/stop":                       {"stack.stop", []string{"name"}},
	"POST /api/stacks/{host}/{name}/start":                      {"stack.start", []string{"name"}},
	"POST /api/stacks/{host}/{name}/restart":                    {"stack.restart", []string{"name"}},
	"POST /api/stacks/{host}/{name}/teardown":                   {"stack.teardown", []string{"name"}},
	"POST /api/stacks/{host}/{name}/restore-data":               {"stack.data_restore", []string{"name"}},
	"POST /api/stacks/{host}/{name}/accept-data":                {"stack.data_accept", []string{"name"}},
	"POST /api/stacks/{host}/{name}/recover":                    {"stack.recover", []string{"name"}},
	"POST /api/stacks/{host}/{name}/goback":                     {"stack.deploy", []string{"name"}},
	"POST /api/stacks/{host}/{name}/job":                        {"stack.job", []string{"name"}},
	"POST /api/stacks/{host}/{name}/jobs/{job}/run":             {"stack.job", []string{"name", "job"}},
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop": {"stack.job.stop", []string{"name", "job", "run"}},
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":           {"stack.job.pause", []string{"name", "job"}},
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":          {"stack.job.resume", []string{"name", "job"}},
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":      {"stack.save.pause", []string{"name", "service"}},
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":     {"stack.save.resume", []string{"name", "service"}},
	"PUT /api/time-zone":                                        {"time-zone.set", nil},
	"DELETE /api/time-zone":                                     {"time-zone.clear", nil},
	"POST /api/stacks/{host}/{name}/backup":                     {"stack.backup.run", []string{"name"}},
	"POST /settings/groups":                                     {"group.create", nil},
	"POST /settings/groups/{id}":                                {"group.update", []string{"id"}},
	"POST /settings/groups/{id}/stacks":                         {"group.update", []string{"id"}},
	"POST /settings/groups/{id}/move":                           {"group.update", []string{"id"}},
	"POST /settings/groups/{id}/rule":                           {"group.update-rule", []string{"id"}},
	"POST /settings/groups/{id}/delete":                         {"group.delete", []string{"id"}},
	"POST /api/groups":                                          {"group.create", nil},
	"PUT /api/groups/{id}":                                      {"group.update", []string{"id"}},
	"DELETE /api/groups/{id}":                                   {"group.delete", []string{"id"}},
	"POST /web/stacks/{host}/{name}/update-rule/group":          {"stack.update-rule.set", []string{"name"}},
	"PUT /api/stacks/{host}/{name}/update-rule/group":           {"stack.update-rule.set", []string{"name"}},
	"POST /api/routines":                                        {"routine.save", nil},
	"PUT /api/routines/{id}":                                    {"routine.save", []string{"id"}},
	"DELETE /api/routines/{id}":                                 {"routine.delete", []string{"id"}},
	"POST /api/routines/{id}/plan":                              {"routine.plan", []string{"id"}},
	"POST /api/routines/{id}/start":                             {"routine.start", []string{"id"}},
	"POST /api/routines/{id}/runs/{run}/continue":               {"routine.continue", []string{"id", "run"}},
	"POST /api/routines/{id}/runs/{run}/stop":                   {"routine.stop", []string{"id", "run"}},
	"POST /api/routines/{id}/runs/{run}/answer":                 {"routine.answer", []string{"id", "run"}},
	"POST /api/routines/{id}/webhook":                           {"routine.webhook.add", []string{"id"}},
	"DELETE /api/routines/{id}/webhook":                         {"routine.webhook.remove", []string{"id"}},
	"POST /web/routines":                                        {"routine.save", nil},
	"POST /web/routines/{id}":                                   {"routine.save", []string{"id"}},
	"POST /web/routines/{id}/delete":                            {"routine.delete", []string{"id"}},
	"POST /web/routines/{id}/plan":                              {"routine.plan", []string{"id"}},
	"POST /web/routines/{id}/start":                             {"routine.start", []string{"id"}},
	"POST /web/routines/{id}/continue":                          {"routine.continue", []string{"id"}},
	"POST /web/routines/{id}/stop":                              {"routine.stop", []string{"id"}},
	"POST /web/routines/{id}/answer":                            {"routine.answer", []string{"id"}},
	"POST /web/routines/{id}/webhook":                           {"routine.webhook.add", []string{"id"}},
	"POST /web/routines/{id}/webhook/delete":                    {"routine.webhook.remove", []string{"id"}},
	"POST /web/hosts/{host}/stop-all":                           {"host.stop-all", []string{"host"}},
	"POST /web/hosts/{host}/bring-back":                         {"host.bring-back", []string{"host"}},
	"POST /web/hosts/{host}/maintenance/stop":                   {"host.maintenance.stop", []string{"host"}},
	"POST /web/hosts/{host}/maintenance/dismiss":                {"host.maintenance.dismiss", []string{"host"}},
	"POST /api/hosts/{host}/stop-all":                           {"host.stop-all", []string{"host"}},
	"POST /api/hosts/{host}/bring-back":                         {"host.bring-back", []string{"host"}},
	"POST /web/stacks/{host}/{name}/job-tab/{job}/run":          {"stack.job", []string{"name", "job"}},
	"POST /web/stacks/{host}/{name}/job-tab/{job}/stop":         {"stack.job.stop", []string{"name", "job"}},
	"POST /web/stacks/{host}/{name}/job-tab/{job}/pause":        {"stack.job.pause", []string{"name", "job"}},
	"POST /web/stacks/{host}/{name}/job-tab/{job}/resume":       {"stack.job.resume", []string{"name", "job"}},
	"POST /web/stacks/{host}/{name}/save-tab/{service}/pause":   {"stack.save.pause", []string{"name", "service"}},
	"POST /web/stacks/{host}/{name}/save-tab/{service}/resume":  {"stack.save.resume", []string{"name", "service"}},
	"POST /web/stacks/{host}/{name}/backups/run":                {"stack.backup.run", []string{"name"}},
	"POST /api/stacks/{host}/{name}/git/pull":                   {"stack.git.pull", []string{"name"}},
	"POST /api/stacks/{host}/{name}/git/push":                   {"stack.git.push", []string{"name"}},
	"PATCH /api/stacks/{host}/{name}/git":                       {"stack.git.source", []string{"name"}},
	"PUT /api/stacks/{host}/{name}/auto-rollback":               {"stack.auto_rollback.set", []string{"name"}},
	"POST /api/stacks/{host}/{name}/diff":                       {"stack.diff", []string{"name"}},
	"POST /api/stacks/{host}/{name}/entrypoint":                 {"stack.entrypoint", []string{"name"}},
	"PUT /api/stacks/{host}/{name}/files/{filename}":            {"stack.file.write", []string{"name", "filename"}},
	"DELETE /api/stacks/{host}/{name}/files/{filename}":         {"stack.file.delete", []string{"name", "filename"}},
	"POST /api/containers/{id}/start":                           {"container.start", []string{"id"}},
	"POST /api/containers/{id}/stop":                            {"container.stop", []string{"id"}},
	"POST /api/containers/{id}/restart":                         {"container.restart", []string{"id"}},
	"POST /api/images/pull":                                     {"image.pull", nil},
	"DELETE /api/images/{id}":                                   {"image.remove", []string{"id"}},
	"POST /api/images/remove-unused":                            {"image.remove_unused", nil},
	"POST /web/disk/remove":                                     {"image.remove_unused", nil},
	"POST /web/networks":                                        {"network.create", nil},
	"POST /web/networks/remove":                                 {"network.remove", nil},
	"POST /settings/general/network-range":                      {"settings.network_range", nil},
	"POST /api/recipes":                                         {"snippet.create", nil},
	"PUT /api/recipes/{slug}":                                   {"snippet.update", []string{"slug"}},
	"PATCH /api/recipes/{slug}":                                 {"snippet.update", []string{"slug"}},
	"DELETE /api/recipes/{slug}":                                {"snippet.delete", []string{"slug"}},
	"POST /web/stacks/{host}/{name}/backups/destination":        {"stack.backup.destination", []string{"name"}},
	"POST /web/stacks/{host}/{name}/backups/job":                {"stack.backup.job", []string{"name"}},
	"DELETE /api/stacks/{host}/{name}/waiting":                  {"stack.wait.cancel", []string{"name"}},
	"POST /api/stacks/{host}/{name}/apply":                      {"stack.deploy", []string{"name"}},
	"POST /api/stacks/{host}/{name}/plan":                       {"stack.host_plan", []string{"name"}},

	// Stacks: browser pages.
	"POST /web/compose":                                 {"compose.convert", nil},
	"POST /web/compose/stacks":                          {"stack.create", nil},
	"POST /web/compose/running":                         {"compose.convert", nil},
	"POST /web/compose/running/stacks":                  {"stack.create", nil},
	"POST /web/compose/several":                         {"compose.convert", nil},
	"POST /web/compose/several/stacks":                  {"stack.create", nil},
	"POST /web/stacks":                                  {"stack.create", nil},
	"POST /web/stacks/git":                              {"stack.create.git", nil},
	"POST /web/stacks/{host}/{name}/host":               {"stack.host_target", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/review":        {"stack.move.review", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/start":         {"stack.move.start", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/cancel":        {"stack.move.cancel", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/continue":      {"stack.move.continue", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/return":        {"stack.move.return", []string{"name"}},
	"POST /web/stacks/{host}/{name}/move/unmark":        {"stack.move.unmark", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/plan":          {"stack.host_plan", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/apply":         {"stack.deploy", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/kept/remove":   {"stack.remove_kept", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/update-pull":   {"stack.host_update_pull", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/cancel":        {"stack.host_cancel", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/acknowledge":   {"stack.host_acknowledge", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/fence":         {"stack.host_fence", []string{"name"}},
	"POST /web/stacks/{host}/{name}/host/discard":       {"stack.host_discard", []string{"name"}},
	"PUT /web/stacks/{host}/{name}":                     {"stack.update", []string{"name"}},
	"POST /web/stacks/{host}/{name}/validate":           {"stack.validate", []string{"name"}},
	"POST /web/stacks/{host}/{name}/validate/saved":     {"stack.validate", []string{"name"}},
	"POST /web/stacks/{host}/{name}/fmt":                {"stack.format", []string{"name"}},
	"POST /web/stacks/{host}/{name}/files":              {"stack.file.create", []string{"name"}},
	"POST /web/stacks/{host}/{name}/files/upload":       {"stack.file.upload", []string{"name"}},
	"PUT /web/stacks/{host}/{name}/files/{filename}":    {"stack.file.write", []string{"name", "filename"}},
	"DELETE /web/stacks/{host}/{name}/files/{filename}": {"stack.file.delete", []string{"name", "filename"}},
	"POST /web/stacks/{host}/{name}/entrypoint":         {"stack.entrypoint", []string{"name"}},
	"PUT /web/stacks/{host}/{name}/git":                 {"stack.git.source", []string{"name"}},
	"POST /web/stacks/{host}/{name}/approval/on":        {"stack.approval.on", []string{"name"}},
	"POST /web/stacks/{host}/{name}/approval/off":       {"stack.approval.off", []string{"name"}},
	"POST /web/stacks/{host}/{name}/auto-rollback":      {"stack.auto_rollback.set", []string{"name"}},
	"POST /web/stacks/{host}/{name}/git/pull":           {"stack.git.pull", []string{"name"}},
	"POST /web/stacks/{host}/{name}/git/remote":         {"stack.git.remote.review", []string{"name"}},
	"POST /web/stacks/{host}/{name}/git/remote/apply":   {"stack.git.remote.use", []string{"name"}},
	"POST /stacks/{host}/{name}/managed-secrets":        {"stack.managed-secrets.bind", []string{"name"}},
	// The secret's name is noted by the handler; the value never is.
	"POST /stacks/{host}/{name}/managed-secrets/typed": {"stack.managed-secrets.type", nil},
	"POST /web/containers/{id}/start":                  {"container.start", []string{"id"}},
	"POST /web/containers/{id}/stop":                   {"container.stop", []string{"id"}},
	"POST /web/containers/{id}/restart":                {"container.restart", []string{"id"}},
	"POST /web/containers/{id}/console":                {"container.console", []string{"id"}},
	"POST /web/hosts/{host}/containers/{id}/start":     {"container.start", []string{"host", "id"}},
	"POST /web/hosts/{host}/containers/{id}/stop":      {"container.stop", []string{"host", "id"}},
	"POST /web/hosts/{host}/containers/{id}/restart":   {"container.restart", []string{"host", "id"}},
	"POST /web/hosts/{host}/containers/{id}/console":   {"container.console", []string{"host", "id"}},
	"POST /web/hosts/{host}/images/{id}/remove":        {"image.remove", []string{"host", "id"}},
	"POST /web/hosts/{host}/images/pull":               {"image.pull", []string{"host"}},
	"POST /web/images/pull":                            {"image.pull", nil},
	"POST /web/recipes":                                {"snippet.create", nil},
	"POST /web/recipe-stacks/{id}":                     {"stack.create", []string{"id"}},
	"PUT /web/recipes/{slug}":                          {"snippet.update", []string{"slug"}},
	"DELETE /web/recipes/{slug}":                       {"snippet.delete", []string{"slug"}},

	// Variables and settings.
	"POST /variables":                      {"variables.update", nil},
	"POST /stacks/{host}/{name}/variables": {"variables.update", []string{"name"}},
	// Secret providers: the handler notes which connection, never a value.
	"POST /settings/secrets":        {"secret.provider.save", nil},
	"POST /settings/secrets/remove": {"secret.provider.remove", nil},
	// Git credentials: the form is never recorded, only that it was sent.
	"POST /settings/git":             {"git.credential.save", nil},
	"POST /settings/git/defaults":    {"git.defaults.save", nil},
	"POST /settings/git/fingerprint": {"git.credential.check", nil},
	"POST /settings/git/delete":      {"git.credential.delete", nil},
	// Registry logins: likewise.
	"POST /settings/registries":        {"registry.login.save", nil},
	"POST /settings/registries/delete": {"registry.login.delete", nil},
	"POST /settings/registries/test":   {"registry.login.test", nil},
	"POST /settings/reliability":       {"reliability.set", nil},
	"POST /settings/foundations":       {"foundations.set", nil},
	"POST /settings/foundations/move":  {"foundations.set", nil},
	"PUT /api/foundations":             {"foundations.set", nil},
	"POST /settings/limits":            {"limits.set", nil},
	"POST /settings/time-zone":         {"time-zone.set", nil},

	// Alerts: the form, which holds keys, is never recorded.
	"POST /settings/alerts":             {"alert.destination.create", nil},
	"POST /settings/alerts/{id}":        {"alert.destination.update", []string{"id"}},
	"POST /settings/alerts/{id}/test":   {"alert.destination.test", []string{"id"}},
	"POST /settings/alerts/{id}/delete": {"alert.destination.delete", []string{"id"}},

	// Webhooks (configuration; signed ingress is not an operator request).
	"POST /api/webhooks/endpoints":                 {"webhook.endpoint.create", nil},
	"PUT /api/webhooks/endpoints/{id}":             {"webhook.endpoint.update", []string{"id"}},
	"DELETE /api/webhooks/endpoints/{id}":          {"webhook.endpoint.delete", []string{"id"}},
	"POST /api/webhooks/endpoints/{id}/rotate":     {"webhook.endpoint.rotate", []string{"id"}},
	"POST /api/webhooks/endpoints/{id}/test":       {"webhook.endpoint.test", []string{"id"}},
	"POST /api/webhooks/triggers":                  {"webhook.trigger.create", nil},
	"PUT /api/webhooks/triggers/{id}":              {"webhook.trigger.update", []string{"id"}},
	"DELETE /api/webhooks/triggers/{id}":           {"webhook.trigger.delete", []string{"id"}},
	"POST /api/webhooks/triggers/{id}/rotate":      {"webhook.trigger.rotate", []string{"id"}},
	"POST /api/webhooks/requests/{id}/resolve":     {"webhook.request.resolve", []string{"id"}},
	"POST /api/webhooks/deliveries/{id}/redeliver": {"webhook.delivery.redeliver", []string{"id"}},

	// Hosts (agent connection).
	"POST /hosts/join":         {"host.join.create", nil},
	"POST /hosts/{id}/name":    {"host.rename", []string{"id"}},
	"POST /hosts/{id}/revoke":  {"host.revoke", []string{"id"}},
	"POST /hosts/{id}/upgrade": {"host.upgrade.request", []string{"id"}},

	// The pending change of a repository's stack. Its commit message is not recorded.
	"POST /web/stacks/{host}/{name}/change/push":               {"stack.change.push", []string{"name"}},
	"POST /web/stacks/{host}/{name}/change/keep":               {"stack.change.keep", []string{"name"}},
	"POST /web/stacks/{host}/{name}/change/discard":            {"stack.change.discard", []string{"name"}},
	"POST /api/stacks/{host}/{name}/change/push":               {"stack.change.push", []string{"name"}},
	"POST /api/stacks/{host}/{name}/change/keep":               {"stack.change.keep", []string{"name"}},
	"DELETE /api/stacks/{host}/{name}/change":                  {"stack.change.discard", []string{"name"}},
	"PUT /api/stacks/{host}/{name}/change/files/{filename}":    {"stack.change.file.write", []string{"name", "filename"}},
	"DELETE /api/stacks/{host}/{name}/change/files/{filename}": {"stack.change.file.delete", []string{"name", "filename"}},
}

// LocalHost is the host recorded for an action on this machine.
const LocalHost = "local"

// localRoutes act only on this machine.
var localRoutes = map[string]bool{
	"POST /web/containers/{id}/start":   true,
	"POST /web/containers/{id}/stop":    true,
	"POST /web/containers/{id}/restart": true,
	"POST /web/containers/{id}/console": true,
	"POST /web/images/pull":             true,
}

// optionQuery are the query flags recorded as options when they are "true", as
// the handlers read them: an emergency stop bypasses Dill, and a forced removal
// removes an image that containers still use.
var optionQuery = map[string][]string{
	"POST /api/containers/{id}/stop": {"emergency"},
	"DELETE /api/images/{id}":        {"force", "kept"},
}

// hostQuery are the routes that act on a paired host when ?host=<id> names one,
// and on this machine when no host is named. The host then comes first in the
// object, as on the host pages' own routes.
var hostQuery = map[string]bool{
	"POST /api/containers/{id}/start":   true,
	"POST /api/containers/{id}/stop":    true,
	"POST /api/containers/{id}/restart": true,
	"POST /api/images/pull":             true,
	"DELETE /api/images/{id}":           true,
}
