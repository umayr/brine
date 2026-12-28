package web

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// packFrom is the smallest answer worth packing.
const packFrom = 1024

var packers = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, 5) // 5 is a level
	return zw
}}

// pack is body as r is sent it: gzipped, where the browser takes that. The
// length of a packed answer tells something of what it holds (BREACH), so one
// with the session's CSRF token in it is sent as it is. Other secrets cannot be
// found by looking: only the parts that show none ask for this, by renderPacked.
func (h *Handler) pack(w http.ResponseWriter, r *http.Request, body []byte) []byte {
	w.Header().Add("Vary", "Accept-Encoding")
	if len(body) < packFrom || !acceptsGzip(r) {
		return body
	}
	if token := h.Auth.CSRFFor(r); token != "" && bytes.Contains(body, []byte(token)) {
		return body
	}
	var packed bytes.Buffer
	zw := packers.Get().(*gzip.Writer)
	defer packers.Put(zw)
	zw.Reset(&packed)
	_, _ = zw.Write(body) // a bytes.Buffer takes everything
	_ = zw.Close()
	w.Header().Set("Content-Encoding", "gzip")
	w.Header().Set("Content-Length", strconv.Itoa(packed.Len()))
	return packed.Bytes()
}

func acceptsGzip(r *http.Request) bool {
	for part := range strings.SplitSeq(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(part, ";")
		if strings.TrimSpace(name) != "gzip" {
			continue
		}
		q, weighed := strings.CutPrefix(strings.TrimSpace(params), "q=")
		if !weighed {
			return true
		}
		weight, err := strconv.ParseFloat(q, 64)
		return err == nil && weight > 0
	}
	return false
}
