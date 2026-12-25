package api

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// SourceSaveObserver is started before stack admission. On a successful
// source save its callback reports whether an automatic checkpoint was missed.
type SourceSaveObserver func(*http.Request) (func(string) store.SourceCheckpointStatus, func())

// Mount registers all /api/* routes on r.
func Mount(r chi.Router, ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, timeouts httpx.Timeouts, deployTimeout time.Duration) {
	MountObservingSourceSaves(r, ag, st, rs, gr, timeouts, deployTimeout, nil)
}

// Startup installs optional recorders before serving requests.
type Startup struct {
	sh *stackHandler
	ch *containerHandler
	ih *imageHandler
}

// MountObservingSourceSaves returns a startup-only installer for local history.
func MountObservingSourceSaves(r chi.Router, ag agent.Agent, st store.StackStore, rs store.RecipeStore, gr *git.Runner, timeouts httpx.Timeouts, deployTimeout time.Duration, observer SourceSaveObserver) *Startup {
	sh := &stackHandler{agent: ag, store: st, git: gr, deployTimeout: deployTimeout, observeSourceSave: observer}
	ch := &containerHandler{agent: ag, store: st, deployTimeout: deployTimeout, stacks: sh}
	ih := &imageHandler{agent: ag}
	rh := &recipeHandler{store: rs}

	r.Route("/api", func(r chi.Router) {
		r.Get("/health", health)
		// Converts and stores nothing; not under /stacks, so no name is shadowed.
		r.With(httpx.Timeout(timeouts.Default)).Post("/compose", sh.compose)

		// Streaming endpoints must outlive the ordinary request timeout.
		r.Get("/containers/{id}/logs", ch.logs)
		r.Get("/stacks/{name}/containers/{container}/logs", sh.containerLogs)
		r.Post("/images/pull", ih.pull)

		// Long-running lifecycle operations. These are bounded by the detached
		// command timeout, not by the HTTP request timeout.
		r.Group(func(r chi.Router) {
			r.Use(httpx.Timeout(timeouts.Lifecycle))
			r.Post("/stacks/{name}/up", sh.up)
			r.Post("/stacks/{name}/plan", sh.planUp)
			r.Post("/stacks/{name}/apply", sh.sendPlan)
			r.Post("/stacks/{name}/update/pull", sh.updatePull)
			r.Post("/stacks/{name}/update", sh.updateApply)
			r.Post("/stacks/{name}/down", sh.down)
			r.Post("/stacks/{name}/stop", sh.stop)
			r.Post("/stacks/{name}/start", sh.start)
			r.Post("/stacks/{name}/restart", sh.restart)
			r.Post("/stacks/{name}/teardown", sh.teardown)
			r.Post("/stacks/{name}/restore-data", sh.restoreData)
			r.Post("/stacks/{name}/accept-data", sh.acceptData)
			r.Post("/stacks/{name}/job", sh.job)
			r.Post("/stacks/{name}/recover", sh.recover)
			r.Post("/stacks/{name}/goback", sh.goBack)
			r.Get("/disk-usage", ih.diskUsage)
			r.Post("/images/remove-unused", ih.removeUnused)
			r.Post("/containers/{id}/start", ch.start)
			r.Post("/containers/{id}/stop", ch.stop)
			r.Post("/containers/{id}/restart", ch.restart)
			r.Post("/stacks/{name}/git/pull", sh.gitPull)
			r.Get("/stacks/{name}/git/push", sh.gitPushReview)
			r.Post("/stacks/{name}/git/push", sh.gitPush)
		})

		// Git creation supplies its own bounded request-cancellable deadline.
		r.Post("/stacks/git", sh.createFromGit)

		// Everything else is short-lived.
		r.Group(func(r chi.Router) {
			r.Use(httpx.Timeout(timeouts.Default))
			// Stacks
			r.Route("/stacks", func(r chi.Router) {
				r.Get("/", sh.list)
				r.Post("/", sh.create)
				r.Route("/{name}", func(r chi.Router) {
					r.Get("/", sh.get)
					r.Put("/", sh.update)
					r.Delete("/", sh.delete)
					r.Get("/plan", sh.plan)
					r.Get("/snapshots", sh.snapshots)
					r.Get("/requests", sh.requests)
					r.Get("/requests/{id}", sh.request)
					r.Get("/validate", sh.validate)
					r.Get("/containers", sh.containers)

					// Multi-file management
					r.Get("/files", sh.listFiles)
					r.Post("/entrypoint", sh.setEntrypoint)
					r.Route("/files/{filename}", func(r chi.Router) {
						r.Get("/", sh.getFile)
						r.Put("/", sh.writeFile)
						r.Delete("/", sh.deleteFile)
					})

					// Git operations (pull/push are mounted in the lifecycle group)
					r.Get("/git", sh.gitInfo)
					r.Patch("/git", sh.gitUpdateSource)
					r.Put("/auto-rollback", sh.setAutoRollback)
				})
			})

			// Containers
			r.Route("/containers", func(r chi.Router) {
				r.Get("/", ch.list)
				r.Route("/{id}", func(r chi.Router) {
					r.Get("/", ch.get)
				})
			})

			// Images
			r.Route("/images", func(r chi.Router) {
				r.Get("/", ih.list)
				r.Delete("/{id}", ih.remove)
			})

			// Recipes
			r.Route("/recipes", func(r chi.Router) {
				r.Get("/", rh.list)
				r.Post("/", rh.create)
				r.Route("/{slug}", func(r chi.Router) {
					r.Get("/", rh.get)
					r.Put("/", rh.update)
					r.Patch("/", rh.updateMeta)
					r.Delete("/", rh.delete)
				})
			})
		})
	})
	return &Startup{sh: sh, ch: ch, ih: ih}
}

// UseRepositoryFetch is startup-only: how a connected repository is brought up
// to date before a stack added from it is pulled.
func (s *Startup) UseRepositoryFetch(fetch func(context.Context, string) error) { s.sh.fetch = fetch }
