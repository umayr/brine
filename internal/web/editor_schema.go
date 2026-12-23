package web

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"sync"
	"time"

	"github.com/umayr/brine/internal/editorschema"
	"github.com/umayr/brine/internal/pkl"
)

const (
	schemaReadLimit = 20 * time.Second
	schemaKept      = 32
	// How long a version that could not be read is not tried again.
	schemaRetry = time.Minute
)

var schemaVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,3})(\.(0|[1-9][0-9]{0,3})){2}$`)

// schemaCache keeps what was read of each published version. One is read at a
// time.
type schemaCache struct {
	mu   sync.Mutex
	read map[string]schemaEntry
}

type schemaEntry struct {
	data json.RawMessage // nil when it could not be read
	at   time.Time
}

func (c *schemaCache) get(version string, read func() ([]byte, error)) json.RawMessage {
	c.mu.Lock()
	defer c.mu.Unlock()
	if entry, ok := c.read[version]; ok && (entry.data != nil || time.Since(entry.at) < schemaRetry) {
		return entry.data
	}
	data, err := read()
	if err != nil || !json.Valid(data) {
		data = nil
	}
	if c.read == nil || len(c.read) >= schemaKept {
		c.read = map[string]schemaEntry{}
	}
	c.read[version] = schemaEntry{data: data, at: time.Now()}
	return data
}

// editorSchema answers what the editor knows about one published version of the
// schema, read from that version's package with Brine's Pkl. Only the official
// package's address is ever made from the request.
func (h *Handler) editorSchema(w http.ResponseWriter, r *http.Request) {
	version := r.URL.Query().Get("version")
	if !schemaVersion.MatchString(version) {
		http.Error(w, "Not a schema version", http.StatusBadRequest)
		return
	}
	answer := struct {
		// Own says that the editor's built-in data is this version's.
		Own    bool            `json:"own,omitempty"`
		Newest string          `json:"newest"`
		Schema json.RawMessage `json:"schema,omitempty"`
	}{Own: version == pkl.OwnSchemaVersion, Newest: pkl.NewSchemaVersion()}
	if !answer.Own && h.agent != nil && h.agent.Dill() != nil && h.agent.Dill().InProcess != nil {
		options := h.agent.Dill().InProcess
		answer.Schema = h.schemas.get(version, func() ([]byte, error) {
			// Not the request's context: others wait for the same answer.
			ctx, cancel := context.WithTimeout(context.Background(), schemaReadLimit)
			defer cancel()
			return editorschema.Reflect(ctx, options.PklPath, options.PklCacheDir, pkl.VersionURI(version))
		})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	_ = json.NewEncoder(w).Encode(answer)
}
