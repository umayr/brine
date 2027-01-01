package web

import (
	"io/fs"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/httpx"
)

// router is where an area has its routes: short and long have a request timeout,
// and the router itself has none.
type router struct {
	chi.Router
	short, long chi.Router
}

// Mount registers the routes of every page on r.
func (h *Handler) Mount(r chi.Router) {
	at := router{r, r.With(httpx.Timeout(h.Timeouts.Default)), r.With(httpx.Timeout(h.Timeouts.Lifecycle))}
	for _, area := range []interface{ routes(router) }{
		h.home, h.activity, h.stacks, h.editor, h.deploys, h.moves, h.updates, h.backups, h.jobs, h.secrets, h.groups, h.routines, h.maintenance,
		h.repositories, h.catalog, h.bring, h.hosts, h.containers, h.logs, h.console, h.objects, h.files, h.settings, h.accounts, h.versions, h.clones,
		&diffPages{h}, &routineAPI{h},
	} {
		area.routes(at)
	}
	// Static assets use the same source tree as templates in dev mode.
	var source fs.FS = staticFS
	if h.Dev {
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
	if !h.Dev {
		staticHandler = serveEmbedded(staticHandler)
	}
	// Require revalidation so a long-running browser session sees updated assets
	// after a rebuild or upgrade. This applies to embedded and dev files alike,
	// but for an embedded file asked for by its content (serveEmbedded).
	r.Handle("/static/*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		staticHandler.ServeHTTP(w, r)
	}))
}
