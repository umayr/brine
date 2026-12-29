package api

import "net/http"

// attention answers what needs a person, as far as whoever asks may see it.
func (a *API) attention(w http.ResponseWriter, r *http.Request) {
	privateResponse(w)
	writeJSON(w, http.StatusOK, a.Attention(r))
}
