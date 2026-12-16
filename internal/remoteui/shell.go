package remoteui

import (
	"bytes"
	"html/template"
	"net/http"
)

// Shell renders a finished page body inside Brine's standard shell (header,
// navigation, palette, keyboard layer and theme). The web package implements it;
// this package cannot import web, so the server passes it in. The body is markup
// this package produced from its own html/template, never request input.
type Shell interface {
	RenderShell(w http.ResponseWriter, r *http.Request, status int, title string, body template.HTML)
}

// standaloneStyle keeps the shell-less document readable and keyboard-usable: it
// wraps long identifiers and hides screen-reader text. It is not the product
// design, which comes from the shell's stylesheets.
const standaloneStyle = `body{font:1rem system-ui;margin:0}.rmt{max-width:70rem;margin:auto;padding:1rem}pre{white-space:pre-wrap;overflow-wrap:anywhere;max-height:24rem;overflow:auto}bdi,dd,li,code{overflow-wrap:anywhere}.rmt-record{white-space:pre-wrap}summary{cursor:pointer}summary:focus-visible{outline:3px solid #1646c4;outline-offset:3px}.sr-only{position:absolute;width:1px;height:1px;padding:0;margin:-1px;overflow:hidden;clip:rect(0,0,0,0);white-space:nowrap;border:0}button,input{font:inherit}input{max-width:100%;box-sizing:border-box}button,a,input{margin:.3rem}button:focus-visible,a:focus-visible,input:focus-visible{outline:3px solid #1646c4;outline-offset:3px}`

// writePage executes t into a buffer and delivers it. With a shell and a request
// it renders inside the shell. Without either (unit tests, or a handler that was
// not given a shell) it writes the body inside a minimal standalone document, so
// no page depends on the shell to render. Template errors are not reported to the
// client, as before; the bytes produced so far are still delivered.
func writePage(w http.ResponseWriter, r *http.Request, shell Shell, status int, title string, t *template.Template, data any) {
	var body bytes.Buffer
	_ = t.Execute(&body, data)
	if shell != nil && r != nil {
		shell.RenderShell(w, r, status, title, template.HTML(body.String()))
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status != http.StatusOK {
		w.WriteHeader(status)
	}
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>` + template.HTMLEscapeString(title) + `</title><style>` + standaloneStyle + `</style></head><body><main>`))
	_, _ = w.Write(body.Bytes())
	_, _ = w.Write([]byte(`</main></body></html>`))
}
