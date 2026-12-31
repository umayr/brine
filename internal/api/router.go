package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
)

// Deps is what the API is made of. Everything but Paired and LocalOff must be
// there.
type Deps struct {
	Agent   agent.Agent
	Stacks  *store.FSStore
	Recipes store.RecipeStore
	Git     *git.Runner
	// Versions keeps the versions of workspace stacks' files.
	Versions      *history.History
	Timeouts      httpx.Timeouts
	DeployTimeout time.Duration
	// Engine is the engine of this machine, which a converted recipe names.
	Engine string
	// Deploys runs the stacks, and Disk removes the images they left.
	Deploys *deploys.Service
	Disk    DiskUsage
	// Words is what the stack page says of err, a refusal of the stack, and
	// DataUnknownNote what it says of the stack's unknown data.
	Words           func(ctx context.Context, stack store.StackID, err error) string
	DataUnknownNote func(stack store.StackID) string
	// Attention is what Needs attention holds for whoever sent r, gathered as for
	// the page.
	Attention func(r *http.Request) findings.Answer
	// LocalOff says why stacks on this machine cannot deploy, one sentence without
	// its full stop; "" where they can.
	LocalOff string
	// Paired are the paired hosts, which the owner names with ?host=<id> on the
	// container and image routes; nil where none can be paired.
	Paired hosts.Directory
	// Fleet reads this machine and the hosts of Paired for the routes that list
	// what they run. It is the one the pages read through.
	Fleet *fleet.Fleet
	// Names is what each host is called in a stack's address.
	Names hosts.Names
	// Agents reaches each host's agent, to read a running app.
	Agents dill.HostAgents
	// Fetch brings a connected repository up to date, before a stack added from it
	// is pulled.
	Fetch func(ctx context.Context, repository string) error
	// RemoveSecretFiles removes the secret files Brine wrote for a stack on its
	// host, and OnDeleted a deleted stack's schedules and triggers.
	RemoveSecretFiles func(context.Context, *store.Stack) error
	OnDeleted         func(context.Context, *store.Stack) error
	// Marked puts what Brine's records say of the containers of one host's
	// stacks into what its engine said.
	Marked func(host string, stacks []*store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo
}

// API answers the /api/* routes.
type API struct {
	Deps
	paired *pairedHosts
}

// New returns an API, or an error that names what d must have and has not.
func New(d Deps) (*API, error) {
	for _, need := range []struct {
		what    string
		missing bool
	}{
		{"Agent", d.Agent == nil}, {"Stacks", d.Stacks == nil}, {"Recipes", d.Recipes == nil}, {"Git", d.Git == nil}, {"Versions", d.Versions == nil},
		{"Deploys", d.Deploys == nil}, {"Words", d.Words == nil}, {"DataUnknownNote", d.DataUnknownNote == nil}, {"Attention", d.Attention == nil}, {"Disk", d.Disk == nil}, {"Agents", d.Agents == nil}, {"Fetch", d.Fetch == nil},
		{"RemoveSecretFiles", d.RemoveSecretFiles == nil}, {"OnDeleted", d.OnDeleted == nil},
		{"Marked", d.Marked == nil}, {"Fleet", d.Fleet == nil},
	} {
		if need.missing {
			return nil, errors.New("the API needs " + need.what)
		}
	}
	a := &API{Deps: d}
	if d.Paired != nil {
		a.paired = &pairedHosts{dir: d.Paired, open: func(id string) engine.Engine { return hostengine.New(d.Paired, id) }, timeout: hostReadTimeout, marked: a.marked, containers: a.readContainers, images: a.readImages}
	}
	return a, nil
}

// readContainers lists a host's containers, this machine's too, for a route that
// only shows them: read now, never a kept result, and an error when that fails.
// The rows are the caller's to change.
func (a *API) readContainers(ctx context.Context, host string) ([]engine.ContainerInfo, error) {
	val, err := a.Fleet.ReadWithin(ctx, host, fleet.KindContainers, fleet.Anew)
	if err != nil {
		return nil, err
	}
	return slices.Clone(val.([]engine.ContainerInfo)), nil
}

// readImages is readContainers for a host's images.
func (a *API) readImages(ctx context.Context, host string) ([]engine.ImageInfo, error) {
	val, err := a.Fleet.ReadWithin(ctx, host, fleet.KindImageList, fleet.Anew)
	if err != nil {
		return nil, err
	}
	return val.([]engine.ImageInfo), nil
}

// marked are one host's containers as the pages show them.
func (a *API) marked(host string, list []engine.ContainerInfo) []engine.ContainerInfo {
	stacks, err := a.Stacks.List()
	if err != nil {
		slog.Warn("containers: stacks not read", "error", err)
	}
	return a.Marked(host, stacks, list)
}

// Mount registers all /api/* routes on r.
func (a *API) Mount(r chi.Router) {
	sh, ch, ih, rh, timeouts := &stackHandler{a}, &containerHandler{a}, &imageHandler{a}, &recipeHandler{a}, a.Timeouts
	r.Route("/api", func(r chi.Router) {
		r.Get("/health", health)
		r.With(httpx.Timeout(timeouts.Default)).Get("/attention", a.attention)
		// Converts and stores nothing; not under /stacks, so no name is shadowed.
		r.With(httpx.Timeout(timeouts.Default)).Post("/compose", sh.compose)

		// Streaming endpoints must outlive the ordinary request timeout.
		r.Get("/containers/{id}/logs", ch.logs)
		r.Get("/stacks/{host}/{name}/containers/{container}/logs", sh.containerLogs)
		r.Post("/images/pull", ih.pull)

		// Long-running lifecycle operations. These are bounded by the detached
		// command timeout, not by the HTTP request timeout.
		r.Group(func(r chi.Router) {
			r.Use(httpx.Timeout(timeouts.Lifecycle))
			r.Post("/stacks/{host}/{name}/up", sh.up)
			r.Post("/stacks/{host}/{name}/plan", sh.planUp)
			r.Post("/stacks/{host}/{name}/apply", sh.sendPlan)
			r.Get("/stacks/{host}/{name}/waiting", sh.waiting)
			r.Delete("/stacks/{host}/{name}/waiting", sh.cancelWaiting)
			r.Post("/stacks/{host}/{name}/update/pull", sh.updatePull)
			r.Post("/stacks/{host}/{name}/update", sh.updateApply)
			r.Post("/stacks/{host}/{name}/down", sh.down)
			r.Post("/stacks/{host}/{name}/stop", sh.stop)
			r.Post("/stacks/{host}/{name}/start", sh.start)
			r.Post("/stacks/{host}/{name}/restart", sh.restart)
			r.Post("/stacks/{host}/{name}/teardown", sh.teardown)
			r.Post("/stacks/{host}/{name}/restore-data", sh.restoreData)
			r.Post("/stacks/{host}/{name}/accept-data", sh.acceptData)
			r.Post("/stacks/{host}/{name}/job", sh.job)
			r.Post("/stacks/{host}/{name}/jobs/{job}/run", sh.runDeployedJob)
			r.Post("/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop", sh.stopJob)
			r.Post("/stacks/{host}/{name}/recover", sh.recover)
			r.Post("/stacks/{host}/{name}/goback", sh.goBack)
			r.Get("/disk-usage", ih.diskUsage)
			r.Post("/images/remove-unused", ih.removeUnused)
			r.Post("/containers/{id}/start", ch.start)
			r.Post("/containers/{id}/stop", ch.stop)
			r.Post("/containers/{id}/restart", ch.restart)
			r.Post("/stacks/{host}/{name}/git/pull", sh.gitPull)
			r.Get("/stacks/{host}/{name}/git/push", sh.gitPushReview)
			r.Post("/stacks/{host}/{name}/git/push", sh.gitPush)
		})

		// Git creation supplies its own bounded request-cancellable deadline.
		r.Post("/stacks/git", sh.createFromGit)

		// Everything else is short-lived.
		r.Group(func(r chi.Router) {
			r.Use(httpx.Timeout(timeouts.Default))
			// The time zone of a job's schedule that names none.
			r.Get("/time-zone", a.timeZone)
			r.Put("/time-zone", a.setTimeZone)
			r.Delete("/time-zone", a.clearTimeZone)

			// Stacks
			r.Route("/stacks", func(r chi.Router) {
				r.Get("/", sh.list)
				r.Post("/", sh.create)
				r.Route("/{host}/{name}", func(r chi.Router) {
					r.Get("/", sh.get)
					r.Put("/", sh.update)
					r.Delete("/", sh.delete)
					r.Get("/plan", sh.plan)
					r.Get("/snapshots", sh.snapshots)
					r.Get("/requests", sh.requests)
					r.Get("/requests/{id}", sh.request)
					r.Get("/jobs", sh.jobs)
					r.Get("/jobs/{job}/runs", sh.jobRuns)
					r.Get("/jobs/{job}/runs/{run}/log", sh.jobLog)
					r.Post("/jobs/{job}/pause", sh.pauseJob)
					r.Post("/jobs/{job}/resume", sh.resumeJob)
					r.Post("/saves/{service}/pause", sh.pauseSave)
					r.Post("/saves/{service}/resume", sh.resumeSave)
					r.Get("/validate", sh.validate)
					r.Get("/containers", sh.containers)

					// Multi-file management
					r.Get("/files", sh.listFiles)
					r.Get("/versions", sh.listVersions)
					r.Get("/versions/{number}", sh.getVersion)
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
}
