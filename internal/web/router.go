package web

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
)

//go:embed static
var staticFS embed.FS

// Mount registers all web routes on r.
func Mount(r chi.Router, h *Handler, timeouts httpx.Timeouts) {
	h.mountWebhooks(r)
	h.mountHosts(r, timeouts)
	h.mountHostDeploys(r)
	h.mountStackBackups(r)
	h.mountUpdateRule(r)
	h.mountReliability(r)
	h.mountAgents(r)
	h.mountFiles(r)
	h.mountRepositories(r, timeouts)
	h.mountChanges(r, timeouts)
	h.mountRuns(r)
	h.mountGroups(r)
	h.mountMoves(r)
	// Static assets use the same source tree as templates in dev mode.
	var source fs.FS = staticFS
	if h.dev {
		source = h.devFS
	}
	var staticHandler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "static filesystem unavailable", http.StatusInternalServerError)
	})
	if source != nil {
		if staticSub, err := fs.Sub(source, "static"); err == nil {
			staticHandler = http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
		}
	}
	// Require revalidation so a long-running browser session sees updated assets
	// after a rebuild or upgrade. This applies to embedded and dev files alike.
	r.Handle("/static/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		staticHandler.ServeHTTP(w, r)
	}))

	// Log streaming must not be cut by a request timeout.
	r.Get("/web/containers/{id}/logs", h.containerLogsSSE)
	r.Get("/web/stacks/{name}/logs", h.stackLogs)
	r.Post("/web/stacks/{name}/logs/save", h.stackLogsSave)
	if h.localConsole != nil {
		r.Post("/web/containers/{id}/console", h.consoleLaunch)
		r.Get("/web/containers/{id}/console", h.consoleAttach)
		r.Post("/web/hosts/{host}/containers/{id}/console", h.hostConsoleLaunch)
		r.Get("/web/hosts/{host}/containers/{id}/console", h.hostConsoleAttach)
	}

	// Git network operations get the lifecycle timeout.
	r.Group(func(r chi.Router) {
		r.Use(httpx.Timeout(timeouts.Lifecycle))
		h.mountCatalogFetches(r)
		r.Post("/web/stacks/{name}/git/pull", h.stackGitPull)
		r.Post("/web/stacks/{name}/git/remote", h.stackGitRemoteReview)
		r.Post("/web/stacks/{name}/git/remote/apply", h.stackGitRemoteApply)
		r.Post("/settings/backup/run", h.backupRun)
		r.Post("/settings/backup/destinations", h.destinationSave)
		r.Post("/settings/backup/destinations/delete", h.destinationDelete)
		// A check asks a registry for each service, one after the other.
		r.Post("/web/stacks/{name}/updates", h.stackUpdates)
		r.Post("/api/stacks/{name}/updates", h.StackUpdates)
		r.Post("/web/containers/{id}/start", h.containerStart)
		r.Post("/web/containers/{id}/stop", h.containerStop)
		r.Post("/web/containers/{id}/restart", h.containerRestart)
		r.Post("/web/hosts/{host}/containers/{id}/start", h.hostContainerChange("start"))
		r.Post("/web/hosts/{host}/containers/{id}/stop", h.hostContainerChange("stop"))
		r.Post("/web/hosts/{host}/containers/{id}/restart", h.hostContainerChange("restart"))
		r.Post("/web/images/pull", h.imagePull)
		r.Post("/web/hosts/{host}/images/pull", h.hostImagePull)
		r.Post("/web/hosts/{host}/images/{id}/remove", h.hostImageRemove)
		// The engine's disk usage call is slow on a big engine.
		r.Get("/web/disk", h.diskUsage)
		r.Post("/web/disk/remove", h.diskRemove)
		// The host checks, then asks its engine.
		r.Post("/web/networks", h.networkCreate)
		r.Post("/web/networks/remove", h.networkRemove)
	})

	// Git creation supplies its own bounded request-cancellable deadline.
	r.Post("/web/stacks/git", h.stackGitCreate)

	// Everything else is short-lived.
	r.Group(func(r chi.Router) {
		r.Use(httpx.Timeout(timeouts.Default))

		// Full-page routes
		r.Get("/", h.dashboard)
		r.Get("/attention", h.attentionPage)
		r.Get("/web/dashboard", h.dashboardBody)
		r.Get("/activity", h.activityList)
		r.Get("/activity/{id}", h.activityDetail)
		r.Get("/settings", h.settingsAppearance)
		r.Get("/settings/secrets", h.secretSettings)
		r.Get("/settings/alerts", h.settingsAlerts)
		r.Get("/settings/alerts/fields", h.alertFields)
		r.Post("/settings/alerts", h.alertSave)
		r.Post("/settings/alerts/{id}", h.alertSave)
		r.Post("/settings/alerts/{id}/test", h.alertTest)
		r.Post("/settings/alerts/{id}/delete", h.alertDelete)
		r.Get("/api/alerts", h.apiAlerts)
		r.Get("/settings/git", h.settingsGit)
		r.Post("/settings/git", h.gitSave)
		r.Post("/settings/git/defaults", h.gitDefaultsSave)
		r.Post("/settings/git/fingerprint", h.gitFingerprint)
		r.Post("/settings/git/delete", h.gitDelete)
		r.Get("/settings/registries", h.settingsRegistries)
		r.Post("/settings/registries", h.registrySave)
		r.Post("/settings/registries/delete", h.registryDelete)
		r.Post("/settings/registries/test", h.registryTest)
		r.Get("/web/stacks/{name}/managed-secrets", h.managedSecrets)
		r.Post("/stacks/{name}/managed-secrets", h.saveManagedSecret)
		r.Post("/stacks/{name}/managed-secrets/typed", h.typedSecret)
		r.Get("/settings/general", h.settingsGeneral)
		r.Post("/settings/general", h.settingsCredentials)
		r.Get("/settings/tokens", h.settingsTokens)
		r.Post("/settings/tokens", h.createToken)
		r.Post("/settings/tokens/revoke", h.revokeToken)
		r.Post("/settings/tokens/days", h.saveTokenDays)
		if h.auth.OIDCEnabled() {
			r.Get("/settings/people", h.settingsPeople)
			// One route each, so that the audit log names what was done.
			r.Post("/settings/people/role", h.changePerson(auth.GiveRole))
			r.Post("/settings/people/disable", h.changePerson(auth.DisablePerson))
			r.Post("/settings/people/enable", h.changePerson(auth.EnablePerson))
			r.Post("/settings/people/remove", h.changePerson(auth.RemoveWaiting))
			r.Post("/settings/people/remove-waiting", h.changePerson(auth.RemoveAllWaiting))
		}
		r.Get("/settings/live-updates", h.settingsLiveUpdates)
		r.Get("/settings/logs", h.settingsLogs)
		r.Get("/settings/audit", h.settingsAudit)
		r.Get("/settings/audit/export", h.settingsAuditExport)
		r.Get("/settings/source-history", h.settingsSourceHistory)
		r.Get("/settings/backup", h.settingsBackup)
		r.Get("/settings/metrics-history", h.settingsMetricsHistory)
		r.Post("/settings/metrics-history/keep", h.settingsMetricsHistoryKeep)
		r.Get("/settings/metrics-history/clear", h.settingsMetricsHistoryClear)
		r.Post("/settings/metrics-history/clear", h.settingsMetricsHistoryClearRun)
		r.Post("/settings/source-history", h.saveSourceHistorySettings)
		r.Get("/variables", h.variablesPage)
		r.Post("/variables", h.variablesSave)
		r.Get("/stacks/{name}/variables", h.variablesPage)
		r.Post("/stacks/{name}/variables", h.variablesSave)
		r.Get("/stacks", h.stackList)
		r.Get("/stacks/new", h.stackNew)
		r.Get("/stacks/{name}", h.stackDetail)
		r.Get("/stacks/{name}/edit", h.stackEditor)
		r.Get("/containers", h.containerList)
		r.Get("/containers/{id}", h.containerDetail)
		r.Get("/images", h.imageList)
		r.Get("/images/disk", h.diskPage)
		r.Get("/resources", h.resourceInventory)
		r.Get("/web/networks/new", h.networkForm)
		r.Post("/settings/general/network-range", h.settingsNetworkRange)
		r.Get("/recipes", h.recipeList)
		r.Get("/recipes/new", h.recipeNew)
		r.Get("/recipes/{slug}/edit", h.recipeEditor)
		r.Get("/recipe-stacks/{id}", h.recipeStackForm)
		r.Get("/api/stacks/{name}/updates", h.StackUpdates)
		h.mountCatalog(r)
		h.mountCatalogPages(r)
		r.Post("/settings/general/brought-in", h.settingsBringStart)
		r.Get("/settings/updates", h.settingsUpdates)
		r.Post("/settings/updates/checks", h.settingsImageUpdates)
		r.Post("/settings/updates/wait", h.settingsUpdateWait)

		// HTMX partial routes
		r.Route("/web", func(r chi.Router) {
			// Command palette data (read-only JSON)
			r.Get("/palette", h.palette)
			// Header attention pill (read-only fragment)
			r.Get("/attention/count", h.attentionCount)

			// The editor's data for the schema version a file amends
			r.Get("/editor/schema", h.editorSchema)

			// Stack partials
			r.Get("/stacks", h.stackInventory)
			r.Get("/stacks/{name}/usage", h.stackUsage)
			r.Post("/stacks", h.stackCreate)
			// Not under /stacks, so that no stack name is shadowed.
			r.Post("/compose", h.stackCompose)
			r.Post("/compose/stacks", h.composeCreate)
			r.Post("/compose/running", h.bringPreview)
			r.Post("/compose/running/stacks", h.bringCreate)
			r.Post("/compose/several", h.bringSeveralPreview)
			r.Post("/compose/several/stacks", h.bringSeveralMake)
			r.Put("/stacks/{name}", h.stackUpdate)
			r.Post("/stacks/{name}/validate", h.stackValidate)
			r.Post("/stacks/{name}/validate/saved", h.stackValidateSaved)
			r.Post("/stacks/{name}/fmt", h.stackFmt)
			r.Get("/stacks/{name}/history", h.stackHistory)
			r.Post("/stacks/{name}/history/review", h.stackSourceReview)
			r.Post("/stacks/{name}/history/confirm", h.stackSourceConfirm)
			r.Post("/stacks/{name}/history/auto-checkpoint", h.stackAutoCheckpoint)
			r.Get("/stacks/{name}/containers", h.stackContainers)

			// Stack file partials
			r.Post("/stacks/{name}/files", h.stackFileCreate)
			r.Post("/stacks/{name}/files/upload", h.stackFileUpload)
			r.Get("/stacks/{name}/download", h.stackFileDownload)
			r.Put("/stacks/{name}/files/{filename}", h.stackFileUpdate)
			r.Delete("/stacks/{name}/files/{filename}", h.stackFileDelete)
			r.Post("/stacks/{name}/entrypoint", h.stackSetEntrypoint)

			// Git partials (pull is mounted in the lifecycle group)
			r.Put("/stacks/{name}/git", h.stackGitUpdateSource)
			r.Post("/stacks/{name}/auto-rollback", h.stackAutoRollback)
			r.Post("/stacks/{name}/version", h.stackVersion)
			r.Post("/stacks/{name}/approval/on", h.stackApproval(true))
			r.Post("/stacks/{name}/approval/off", h.stackApproval(false))

			// Container partials
			r.Get("/containers", h.containerRows)
			r.Get("/containers/{id}/metrics", h.containerMetrics)

			// Image partials
			r.Get("/images", h.imageRows)

			// Recipe partials
			r.Post("/recipes", h.recipeCreate)
			r.Put("/recipes/{slug}", h.recipeUpdate)
			r.Delete("/recipes/{slug}", h.recipeDelete)
			r.Get("/recipes", h.recipeRows)
			r.Post("/recipe-stacks/{id}", h.recipeStackCreate)
		})
	})
}
