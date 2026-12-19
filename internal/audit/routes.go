package audit

// Rule names the action recorded for one state-changing route and which route
// parameters identify the object it acts on.
type Rule struct {
	Action string
	Object []string // route parameter names joined with "/" to form the object
}

// Routes is the explicit route to action table, keyed "METHOD pattern" where the
// pattern is the chi route pattern without a trailing slash. Requests handled
// before routing (authentication pages, remote pages) are keyed by literal path.
//
// Every state-changing route registered by the server must appear here;
// TestEveryMutatingRouteIsAudited in internal/server fails otherwise, so a new
// route cannot silently skip auditing. A route that is missing is still
// recorded, as Unmapped.
var Routes = map[string]Rule{
	// Authentication and sessions.
	"POST /login":             {"auth.login", nil},
	"POST /logout":            {"auth.logout", nil},
	"POST /recover-member":    {"member.recover", nil},
	"POST /accept-invitation": {"member.accept-invitation", nil},
	"POST /member/recovery":   {"member.mailbox", nil},
	"POST /settings/general":  {"credentials.update", nil},

	// Backup.
	"POST /api/backup":          {"backup.run", nil},
	"POST /settings/backup/run": {"backup.run", nil},

	// Stacks: REST API.
	"POST /api/stacks":                                {"stack.create", nil},
	"POST /api/stacks/git":                            {"stack.create.git", nil},
	"PUT /api/stacks/{name}":                          {"stack.update", []string{"name"}},
	"DELETE /api/stacks/{name}":                       {"stack.delete", []string{"name"}},
	"POST /api/stacks/{name}/up":                      {"stack.deploy", []string{"name"}},
	"POST /api/stacks/{name}/down":                    {"stack.down", []string{"name"}},
	"POST /api/stacks/{name}/stop":                    {"stack.stop", []string{"name"}},
	"POST /api/stacks/{name}/start":                   {"stack.start", []string{"name"}},
	"POST /api/stacks/{name}/restart":                 {"stack.restart", []string{"name"}},
	"POST /api/stacks/{name}/teardown":                {"stack.teardown", []string{"name"}},
	"POST /api/stacks/{name}/git/pull":                {"stack.git.pull", []string{"name"}},
	"POST /api/stacks/{name}/git/push":                {"stack.git.push", []string{"name"}},
	"PATCH /api/stacks/{name}/git":                    {"stack.git.source", []string{"name"}},
	"POST /api/stacks/{name}/entrypoint":              {"stack.entrypoint", []string{"name"}},
	"PUT /api/stacks/{name}/files/{filename}":         {"stack.file.write", []string{"name", "filename"}},
	"DELETE /api/stacks/{name}/files/{filename}":      {"stack.file.delete", []string{"name", "filename"}},
	"POST /api/stacks/{name}/secret-bindings/preview": {"stack.secrets.retired", []string{"name"}},
	"POST /api/stacks/{name}/secret-bindings/confirm": {"stack.secrets.retired", []string{"name"}},
	"PUT /api/stacks/{name}/secret-bindings":          {"stack.secrets.retired", []string{"name"}},
	"POST /api/stacks/{name}/secret-bindings/status":  {"stack.secrets.retired", []string{"name"}},
	"POST /api/containers/{id}/start":                 {"container.start", []string{"id"}},
	"POST /api/containers/{id}/stop":                  {"container.stop", []string{"id"}},
	"POST /api/containers/{id}/restart":               {"container.restart", []string{"id"}},
	"POST /api/images/pull":                           {"image.pull", nil},
	"DELETE /api/images/{id}":                         {"image.remove", []string{"id"}},
	"POST /api/recipes":                               {"snippet.create", nil},
	"PUT /api/recipes/{slug}":                         {"snippet.update", []string{"slug"}},
	"PATCH /api/recipes/{slug}":                       {"snippet.update", []string{"slug"}},
	"DELETE /api/recipes/{slug}":                      {"snippet.delete", []string{"slug"}},

	// Stacks: browser pages.
	"POST /web/stacks":                                {"stack.create", nil},
	"POST /web/stacks/git":                            {"stack.create.git", nil},
	"POST /web/stacks/{name}/host":                    {"stack.host_target", []string{"name"}},
	"POST /web/stacks/{name}/host/plan":               {"stack.host_plan", []string{"name"}},
	"POST /web/stacks/{name}/host/apply":              {"stack.host_deploy", []string{"name"}},
	"POST /web/stacks/{name}/host/cancel":             {"stack.host_cancel", []string{"name"}},
	"POST /web/stacks/{name}/host/acknowledge":        {"stack.host_acknowledge", []string{"name"}},
	"POST /web/stacks/{name}/host/fence":              {"stack.host_fence", []string{"name"}},
	"POST /web/stacks/{name}/host/discard":            {"stack.host_discard", []string{"name"}},
	"PUT /web/stacks/{name}":                          {"stack.update", []string{"name"}},
	"POST /web/stacks/{name}/validate":                {"stack.validate", []string{"name"}},
	"POST /web/stacks/{name}/fmt":                     {"stack.format", []string{"name"}},
	"POST /web/stacks/{name}/staging/prepare":         {"stack.staging.prepare", []string{"name"}},
	"POST /web/stacks/{name}/staging/confirm":         {"stack.staging.confirm", []string{"name"}},
	"POST /web/stacks/{name}/history/review":          {"stack.restore.review", []string{"name"}},
	"POST /web/stacks/{name}/history/confirm":         {"stack.restore.confirm", []string{"name"}},
	"POST /web/stacks/{name}/history/auto-checkpoint": {"stack.checkpoint.set", []string{"name"}},
	"POST /web/stacks/{name}/files":                   {"stack.file.create", []string{"name"}},
	"PUT /web/stacks/{name}/files/{filename}":         {"stack.file.write", []string{"name", "filename"}},
	"DELETE /web/stacks/{name}/files/{filename}":      {"stack.file.delete", []string{"name", "filename"}},
	"POST /web/stacks/{name}/entrypoint":              {"stack.entrypoint", []string{"name"}},
	"PUT /web/stacks/{name}/git":                      {"stack.git.source", []string{"name"}},
	"POST /web/stacks/{name}/git/pull":                {"stack.git.pull", []string{"name"}},
	"POST /web/stacks/{name}/broker/prepare":          {"stack.secrets.prepare", []string{"name"}},
	"POST /web/stacks/{name}/broker/confirm":          {"stack.secrets.confirm", []string{"name"}},
	"POST /web/stacks/{name}/broker/status":           {"stack.secrets.status", []string{"name"}},
	"POST /web/stacks/{name}/broker/migrate":          {"stack.secrets.migrate", []string{"name"}},
	"POST /stacks/{name}/secrets":                     {"stack.secrets.bind", []string{"name"}},
	"POST /stacks/{name}/managed-secrets":             {"stack.managed-secrets.bind", []string{"name"}},
	"POST /web/containers/{id}/start":                 {"container.start", []string{"id"}},
	"POST /web/containers/{id}/stop":                  {"container.stop", []string{"id"}},
	"POST /web/containers/{id}/restart":               {"container.restart", []string{"id"}},
	"POST /web/containers/{id}/console":               {"container.console", []string{"id"}},
	"POST /web/hosts/{host}/containers/{id}/start":    {"container.start", []string{"host", "id"}},
	"POST /web/hosts/{host}/containers/{id}/stop":     {"container.stop", []string{"host", "id"}},
	"POST /web/hosts/{host}/containers/{id}/restart":  {"container.restart", []string{"host", "id"}},
	"POST /web/hosts/{host}/images/{id}/remove":       {"image.remove", []string{"host", "id"}},
	"POST /web/hosts/{host}/images/pull":              {"image.pull", []string{"host"}},
	"POST /web/images/pull":                           {"image.pull", nil},
	"POST /web/recipes":                               {"snippet.create", nil},
	"PUT /web/recipes/{slug}":                         {"snippet.update", []string{"slug"}},
	"DELETE /web/recipes/{slug}":                      {"snippet.delete", []string{"slug"}},

	// Variables and settings.
	"POST /variables":               {"variables.update", nil},
	"POST /settings/variables":      {"variables.update", nil},
	"POST /stacks/{name}/variables": {"variables.update", []string{"name"}},
	"POST /settings/source-history": {"settings.source-history", nil},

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
	"POST /hosts/join":        {"host.join.create", nil},
	"POST /hosts/{id}/revoke": {"host.revoke", []string{"id"}},

	// Remote targets: served before chi routing, so keyed by literal path.
	"POST /remote/deployment":                {"target.deploy.open", nil},
	"POST /remote/archive/metadata":          {"target.archive.metadata", nil},
	"POST /remote/forget":                    {"target.forget", nil},
	"POST /remote/pair":                      {"target.pair", nil},
	"POST /remote/session":                   {"target.session", nil},
	"POST /remote/logs":                      {"target.logs", nil},
	"POST /remote/inspect":                   {"target.inspect", nil},
	"POST /remote/deployment/create":         {"target.deploy.create", nil},
	"POST /remote/deployment/stage":          {"target.deploy.stage", nil},
	"POST /remote/deployment/prepare":        {"target.deploy.prepare", nil},
	"POST /remote/deployment/apply-prepared": {"target.deploy.apply", nil},
	"POST /remote/deployment/review":         {"target.deploy.review", nil},
	"POST /remote/deployment/recover":        {"target.deploy.recover", nil},
	"POST /remote/deployment/git":            {"target.deploy.git", nil},
	"POST /remote/deployment/git-config":     {"target.deploy.git-config", nil},
	"POST /remote/deployment/remove-preview": {"target.deploy.remove-preview", nil},
	"POST /remote/deployment/stop-preview":   {"target.deploy.stop-preview", nil},
}

// hostQuery are the routes that act on a paired host when ?host=<id> names one.
// The host then comes first in the object, as on the host pages' own routes.
var hostQuery = map[string]bool{
	"POST /api/containers/{id}/start":   true,
	"POST /api/containers/{id}/stop":    true,
	"POST /api/containers/{id}/restart": true,
	"POST /api/images/pull":             true,
	"DELETE /api/images/{id}":           true,
}

// remoteFallback is recorded for any other state-changing request under /remote.
const remoteFallback = "target.request"
