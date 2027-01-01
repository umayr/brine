package web

import (
	"bytes"
	"cmp"
	"net/http"
	"slices"
	"strings"
)

// refusedData is a page in place of one that was refused or is not there.
type refusedData struct {
	pageData
	Title, Why, Back, BackTo string
}

// Pages draws in the app what next answers to a browser's own navigation with a
// plain error, under the same status. Scripts, htmx and the API get the words
// alone. It lets nothing through that next refused: auth.SetPages runs it for a
// signed-in person, around the check of the role too.
func (h *Handler) Pages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "text/html") || r.Header.Get("HX-Request") != "" || strings.HasPrefix(r.URL.Path, "/api/") {
			next.ServeHTTP(w, r)
			return
		}
		answer := &plainError{ResponseWriter: w}
		next.ServeHTTP(answer, r)
		if answer.status == 0 {
			return
		}
		w.Header().Del("Content-Length")
		w.Header().Set("Cache-Control", "no-store")
		h.render(&withStatus{w, answer.status}, "refused.html", h.refusal(r, answer.status, answer.text.String()))
	})
}

func (h *Handler) refusal(r *http.Request, status int, why string) *refusedData {
	d := &refusedData{Title: "Not accepted", Why: strings.TrimSpace(why), Back: "/", BackTo: "Dashboard"}
	switch {
	case status == http.StatusNotFound:
		d.Title = "Not found"
		if strings.HasPrefix(d.Why, "404 ") {
			d.Why = "It may have been removed, or the address is wrong."
		}
	case status == http.StatusForbidden:
		d.Title = "Not allowed"
	case status >= http.StatusInternalServerError:
		d.Title = "Brine could not do it"
	}
	if d.Why != "" {
		d.Why = strings.ToUpper(d.Why[:1]) + d.Why[1:]
	}
	// The list it would be in, unless that is what was refused.
	section, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if rest != "" && slices.Contains([]string{"stacks", "containers", "resources", "hosts", "activity", "routines", "recipes", "repositories", "settings"}, section) {
		d.Back, d.BackTo = "/"+section, strings.ToUpper(section[:1])+section[1:]
	}
	d.pageData = h.head(r, cmp.Or(section, "dashboard"))
	return d
}

// plainError keeps a plain-text error back, for a page to say it, and passes
// everything else on.
type plainError struct {
	http.ResponseWriter
	status int // of the error kept back
	text   bytes.Buffer
}

func (p *plainError) WriteHeader(status int) {
	if status >= http.StatusBadRequest && strings.HasPrefix(p.Header().Get("Content-Type"), "text/plain") {
		p.status = status
		return
	}
	p.ResponseWriter.WriteHeader(status)
}

func (p *plainError) Write(b []byte) (int, error) {
	if p.status == 0 {
		return p.ResponseWriter.Write(b)
	}
	if room := 2000 - p.text.Len(); room > 0 {
		p.text.Write(b[:min(room, len(b))])
	}
	return len(b), nil
}

// Flush is for a stream, which asks its writer for it.
func (p *plainError) Flush() { _ = http.NewResponseController(p.ResponseWriter).Flush() }

func (p *plainError) Unwrap() http.ResponseWriter { return p.ResponseWriter }

// withStatus answers with a status under the headers its writer sets last.
type withStatus struct {
	http.ResponseWriter
	status int
}

func (s *withStatus) Write(b []byte) (int, error) {
	if s.status != 0 {
		s.ResponseWriter.WriteHeader(s.status)
		s.status = 0
	}
	return s.ResponseWriter.Write(b)
}
