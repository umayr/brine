package httpx

import (
	"mime"
	"net/http"
	"strconv"
	"strings"
)

// ServeAttachment sends data as a download of the bytes it holds: never as a
// page, whatever the name or the content, so a kept file cannot run in the
// operator's session.
func ServeAttachment(w http.ResponseWriter, name string, data []byte) {
	safe := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' {
			return '_'
		}
		return r
	}, name)
	if safe == "" || safe == "." || safe == ".." {
		safe = "download"
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Cache-Control", "no-store")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safe}))
	h.Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}
