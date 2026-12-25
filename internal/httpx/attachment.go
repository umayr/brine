package httpx

import (
	"mime"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

// ServeAttachment sends data as a download of the bytes it holds: never as a
// page, whatever the name or the content, so a kept file cannot run in the
// operator's session.
func ServeAttachment(w http.ResponseWriter, name string, data []byte) {
	AttachmentHeaders(w, name)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

// AttachmentHeaders are those of such a download.
func AttachmentHeaders(w http.ResponseWriter, name string) {
	safe := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, strings.ToValidUTF8(name, "_"))
	if safe == "" || safe == "." || safe == ".." {
		safe = "download"
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safe}))
}
