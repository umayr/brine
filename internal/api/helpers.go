package api

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/store"
)

func health(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// refuseStaleSave answers a save whose If-Match header, the SHA-256 of the
// content it was made from, no longer matches the file. Without the header the
// save replaces whatever is there. The caller holds the stack.
func refuseStaleSave(w http.ResponseWriter, r *http.Request, current func() (string, error)) bool {
	base := strings.Trim(r.Header.Get("If-Match"), `"`)
	if base == "" {
		return false
	}
	content, err := current()
	if err != nil || store.ContentHash([]byte(content)) != base {
		writeError(w, http.StatusPreconditionFailed, "the file changed or cannot be read; nothing was saved")
		return true
	}
	return false
}

// maxJSONBody is more than a stack's source can take up as JSON, each byte
// escaped.
const maxJSONBody = 32 << 20

// decodeJSON reads a request's body into v, no more than maxJSONBody of it.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(v)
}
