package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/webhooks"
)

type WebhookOption struct {
	StackID    string   `json:"stack_id"`
	StackName  string   `json:"stack_name"`
	TargetID   string   `json:"target_id"`
	TargetName string   `json:"target_name"`
	Actions    []string `json:"actions"`
}
type WebhookOptions interface {
	WebhookOptions(context.Context) ([]WebhookOption, error)
}

func hooksReply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	if code != 204 {
		json.NewEncoder(w).Encode(v)
	}
}
func hooksError(w http.ResponseWriter, e error) {
	code := 503
	message := "Webhook storage or execution admission is unavailable"
	switch {
	case errors.Is(e, webhooks.ErrInvalid):
		code = 400
		message = "Invalid webhook configuration"
	case errors.Is(e, webhooks.ErrNotFound):
		code = 404
		message = "Webhook record not found"
	case errors.Is(e, webhooks.ErrConflict):
		code = 409
		message = "The record changed or this action is no longer permitted. Refresh and review again."
	case errors.Is(e, webhooks.ErrOff):
		code = 409
		message = "Webhooks are off. Switch them on under Settings, Webhooks."
	case errors.Is(e, webhooks.ErrCapacity):
		message = "Webhook capacity is exhausted"
	case errors.Is(e, webhooks.ErrUnsupported):
		code = 403
		message = "This action is unavailable for the selected stack and target"
	}
	hooksReply(w, code, map[string]string{"error": message})
}
func hooksDecode(w http.ResponseWriter, r *http.Request, v any) bool {
	media, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if e != nil || media != "application/json" {
		hooksReply(w, 415, map[string]string{"error": "Expected application/json"})
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		hooksReply(w, 400, map[string]string{"error": "Invalid JSON request"})
		return false
	}
	return true
}
func (h *settingsPages) hooksGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !auth.Authenticated(r) {
			hooksReply(w, 401, map[string]string{"error": "Authentication is required"})
			return
		}
		if r.Method != http.MethodGet && !auth.CookieAuthenticated(r) {
			hooksReply(w, 403, map[string]string{"error": "Sign in with a browser session to manage webhooks"})
			return
		}
		if r.Method != http.MethodGet {
			ctx, release, ok := h.Auth.SubmissionLease(r)
			if !ok {
				hooksReply(w, 403, map[string]string{"error": "Browser session changed; sign in again"})
				return
			}
			defer release()
			r = r.WithContext(ctx)
		}
		if h.Webhooks == nil {
			hooksReply(w, 503, map[string]string{"error": h.noWebhooks()})
			return
		}
		next(w, r)
	}
}
func (h *settingsPages) webhooksPage(w http.ResponseWriter, r *http.Request) {
	off := ""
	if h.Webhooks == nil {
		off = h.noWebhooks()
	}
	w.Header().Set("Cache-Control", "no-store")
	// Of strings, so it cannot fail.
	holds, _ := json.Marshal(heldNotes)
	h.render(w, "settings/webhooks.html", struct {
		pageData
		Off    string // why there is nothing to show
		Switch featureSwitch
		Holds  string // heldNotes, for the list of requests
	}{h.head(r, "settings"), off, h.switchOf(r, switches.Webhooks, h.Webhooks != nil), string(holds)})
}

func (h *settingsPages) webhookRoutes(r router) {
	r.Get("/settings/webhooks", h.webhooksPage)
	r.Route("/api/webhooks", func(r chi.Router) {
		r.Get("/", h.hooksGuard(h.hooksInventory))
		r.Post("/endpoints", h.hooksGuard(h.hooksSaveEndpoint))
		r.Put("/endpoints/{id}", h.hooksGuard(h.hooksSaveEndpoint))
		r.Delete("/endpoints/{id}", h.hooksGuard(h.hooksEndpointAction))
		r.Post("/endpoints/{id}/rotate", h.hooksGuard(h.hooksEndpointAction))
		r.Post("/endpoints/{id}/test", h.hooksGuard(h.hooksEndpointAction))
		r.Post("/triggers", h.hooksGuard(h.hooksSaveTrigger))
		r.Put("/triggers/{id}", h.hooksGuard(h.hooksSaveTrigger))
		r.Delete("/triggers/{id}", h.hooksGuard(h.hooksTriggerAction))
		r.Post("/triggers/{id}/rotate", h.hooksGuard(h.hooksTriggerAction))
		r.Get("/deliveries/{id}/attempts", h.hooksGuard(func(w http.ResponseWriter, r *http.Request) {
			v, e := h.Webhooks.Attempts(r.Context(), chi.URLParam(r, "id"))
			if e != nil {
				hooksError(w, e)
				return
			}
			hooksReply(w, 200, map[string]any{"attempts": v})
		}))
		r.Post("/deliveries/{id}/redeliver", h.hooksGuard(func(w http.ResponseWriter, r *http.Request) {
			if !hooksDecode(w, r, &struct{}{}) {
				return
			}
			if e := h.Webhooks.Redeliver(r.Context(), chi.URLParam(r, "id")); e != nil {
				hooksError(w, e)
				return
			}
			hooksReply(w, 202, map[string]any{})
		}))
		r.Get("/requests", h.hooksGuard(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("unresolved") == "1" {
				v, next, e := h.Webhooks.UnresolvedRequests(r.Context(), r.URL.Query().Get("cursor"))
				if e != nil {
					hooksError(w, e)
					return
				}
				hooksReply(w, 200, map[string]any{"requests": webhooks.Shown(v...), "next_cursor": next, "can_manage": auth.CookieAuthenticated(r)})
				return
			}
			v, e := h.Webhooks.Requests(r.Context(), r.URL.Query().Get("trigger_id"))
			if e != nil {
				hooksError(w, e)
				return
			}
			hooksReply(w, 200, map[string]any{"requests": webhooks.Shown(v...)})
		}))
		r.Post("/requests/{id}/resolve", h.hooksGuard(func(w http.ResponseWriter, r *http.Request) {
			var input struct {
				ExpectedUpdated time.Time `json:"expected_updated"`
				Inspected       bool      `json:"inspected"`
			}
			if !hooksDecode(w, r, &input) {
				return
			}
			if !input.Inspected || input.ExpectedUpdated.IsZero() {
				hooksError(w, webhooks.ErrInvalid)
				return
			}
			if e := h.Webhooks.ResolveRequest(r.Context(), chi.URLParam(r, "id"), input.ExpectedUpdated); e != nil {
				hooksError(w, e)
				return
			}
			hooksReply(w, 200, map[string]any{})
		}))
	})
}
func (h *settingsPages) hooksInventory(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	endpoints, e := h.Webhooks.Endpoints(ctx)
	if e != nil {
		hooksError(w, e)
		return
	}
	triggers, e := h.Webhooks.Triggers(ctx)
	if e != nil {
		hooksError(w, e)
		return
	}
	deliveries, e := h.Webhooks.Deliveries(ctx, r.URL.Query().Get("endpoint_id"))
	if e != nil {
		hooksError(w, e)
		return
	}
	requests, e := h.Webhooks.Requests(ctx, "")
	if e != nil {
		hooksError(w, e)
		return
	}
	options := []WebhookOption{}
	optionsAvailable := false
	optionsPartial := false
	if provider, ok := h.Triggers.(WebhookOptions); ok {
		optionCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		options, e = provider.WebhookOptions(optionCtx)
		cancel()
		if e == nil || errors.Is(e, webhooks.ErrPartialInventory) {
			optionsPartial = errors.Is(e, webhooks.ErrPartialInventory)
			optionsAvailable = true
		} else {
			options = []WebhookOption{}
		}
		if options == nil {
			options = []WebhookOption{}
		}
	}
	// A trigger whose stack has no current choice, such as one bound to an old
	// HTTPS target, is still named from local inventory.
	stackNames := map[string]string{}
	if resolver, ok := h.Triggers.(ActivityNameResolver); ok {
		if names, _, err := resolver.ActivityNames(); err == nil {
			for _, t := range triggers {
				if name := names[t.StackID]; name != "" {
					stackNames[t.StackID] = name
				}
			}
		}
	}
	// A stack that cannot be listed or read is not said to be deleted.
	deleted := []string{}
	if resolver, ok := h.Triggers.(ActivityNameResolver); ok {
		names, _, err := resolver.ActivityNames()
		if broken, brokenErr := h.Stacks.Unreadable(); err == nil && brokenErr == nil && len(broken) == 0 {
			for _, t := range triggers {
				if names[t.StackID] == "" {
					deleted = append(deleted, t.ID)
				}
			}
		}
	}
	damaged, e := h.Webhooks.DamagedRequests(ctx)
	if e != nil {
		hooksError(w, e)
		return
	}
	expired := []string{}
	for _, t := range triggers {
		if t.Expired(time.Now()) {
			expired = append(expired, t.ID)
		}
	}
	hooksReply(w, 200, map[string]any{"expired_triggers": expired, "deleted_stack_triggers": deleted, "stack_names": stackNames, "endpoints": endpoints, "triggers": triggers, "deliveries": deliveries, "requests": webhooks.Shown(requests...), "damaged_requests": damaged, "catalog": webhooks.Catalog, "event_labels": webhooks.EventLabels(), "actions": webhooks.Actions, "options": options, "options_available": optionsAvailable, "options_partial": optionsPartial, "can_manage": auth.CookieAuthenticated(r), "on": h.Switches.On(switches.Webhooks), "health": h.Webhooks.Health()})
}
func (h *settingsPages) hooksSaveEndpoint(w http.ResponseWriter, r *http.Request) {
	var ep webhooks.Endpoint
	if !hooksDecode(w, r, &ep) {
		return
	}
	id := chi.URLParam(r, "id")
	if id != ep.ID || (r.Method == http.MethodPost && ep.ID != "") {
		hooksError(w, webhooks.ErrInvalid)
		return
	}
	saved, key, e := h.Webhooks.SaveEndpoint(r.Context(), ep)
	if e != nil {
		hooksError(w, e)
		return
	}
	code := 200
	if r.Method == http.MethodPost {
		code = 201
	}
	hooksReply(w, code, map[string]any{"endpoint": saved, "secret": key})
}
func (h *settingsPages) hooksEndpointAction(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if r.Method == http.MethodDelete {
		var in struct {
			Version int64 `json:"version"`
		}
		if !hooksDecode(w, r, &in) {
			return
		}
		if e := h.Webhooks.DeleteEndpoint(r.Context(), id, in.Version); e != nil {
			hooksError(w, e)
			return
		}
		hooksReply(w, 204, nil)
		return
	}
	if chi.RouteContext(r.Context()).RoutePattern() == "/api/webhooks/endpoints/{id}/rotate" {
		var in struct {
			Version int64 `json:"version"`
		}
		if !hooksDecode(w, r, &in) {
			return
		}
		key, e := h.Webhooks.RotateSecret(r.Context(), id, in.Version)
		if e != nil {
			hooksError(w, e)
			return
		}
		hooksReply(w, 200, map[string]string{"secret": key})
		return
	}
	if !hooksDecode(w, r, &struct{}{}) {
		return
	}
	delivery, e := h.Webhooks.Test(r.Context(), id)
	if e != nil {
		hooksError(w, e)
		return
	}
	hooksReply(w, 202, map[string]any{"delivery": delivery})
}
func (h *settingsPages) hooksSaveTrigger(w http.ResponseWriter, r *http.Request) {
	var t webhooks.Trigger
	if !hooksDecode(w, r, &t) {
		return
	}
	if chi.URLParam(r, "id") != t.ID || (r.Method == http.MethodPost && t.ID != "") {
		hooksError(w, webhooks.ErrInvalid)
		return
	}
	// An update rule is checked and saved on its stack's page.
	if t.Action == webhooks.ActionAutoUpdate {
		hooksError(w, webhooks.ErrUnsupported)
		return
	}
	if t.Enabled {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if h.Triggers == nil {
			hooksError(w, webhooks.ErrUnsupported)
			return
		}
		if e := h.Triggers.Validate(ctx, t); e != nil {
			hooksError(w, webhooks.ErrUnsupported)
			return
		}
	}
	saved, key, e := h.Webhooks.SaveTrigger(r.Context(), t)
	if e != nil {
		hooksError(w, e)
		return
	}
	code := 200
	if r.Method == http.MethodPost {
		code = 201
	}
	hooksReply(w, code, map[string]any{"trigger": saved, "secret": key})
}
func (h *settingsPages) hooksTriggerAction(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Version int64 `json:"version"`
	}
	if !hooksDecode(w, r, &in) {
		return
	}
	id := chi.URLParam(r, "id")
	if r.Method == http.MethodDelete {
		if e := h.Webhooks.DeleteTrigger(r.Context(), id, in.Version); e != nil {
			hooksError(w, e)
			return
		}
		hooksReply(w, 204, nil)
		return
	}
	key, e := h.Webhooks.RotateTriggerSecret(r.Context(), id, in.Version)
	if e != nil {
		hooksError(w, e)
		return
	}
	hooksReply(w, 200, map[string]string{"secret": key})
}
