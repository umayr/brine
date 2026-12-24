package web

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"strings"
	"sync"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/pkl"
)

//go:embed templates
var templateFS embed.FS

// templateSet holds all parsed templates.
type templateSet struct {
	partials map[string]*template.Template
	pages    map[string]*template.Template
	funcs    template.FuncMap
}

var funcMap = template.FuncMap{
	"canRun":            canRun,
	"canOwn":            canOwn,
	"dict":              dict,
	"crumbs":            crumbs,
	"icon":              icon,
	"markKind":          markKind,
	"levelName":         levelName,
	"noticeLevel":       noticeLevel,
	"autoTone":          autoTone,
	"hostMark":          hostMark,
	"checksShown":       checksShown,
	"unchecked":         unchecked,
	"pips":              pips,
	"meter":             meter,
	"attr":              attr,
	"statebarSummary":   statebarSummary,
	"formatBytes":       formatBytes,
	"describePlanPort":  describePlanPort,
	"isPlanPort":        func(field string) bool { return strings.HasPrefix(field, "port.") },
	"rawJSON":           rawJSON,
	"shortID":           shortID,
	"shortImage":        shortImage,
	"containerClass":    classifyContainer,
	"containerHealth":   containerHealth,
	"restartCount":      restartCount,
	"toJSON":            toJSON,
	"imageName":         imageName,
	"imageRef":          splitImageRef,
	"hostsNotAnswering": hostsNotAnswering,
	"dillSchema":        func() string { return pkl.SchemaURI },
	// gitDiverged is whether a stack's last pull was refused for a reason that
	// taking the remote's version settles.
	"gitDiverged": func(syncError string) bool {
		return syncError == gitpkg.ErrDiverged.Error() || syncError == gitpkg.ErrBranchChanged.Error() ||
			strings.HasPrefix(syncError, gitpkg.ErrEditsOverlap.Error())
	},
}

// imageRef is an image reference cut for showing: Head ends twelve characters
// into a digest, Rest is what the page folds away. The two are the reference.
type imageRef struct{ Head, Rest string }

func splitImageRef(ref string) imageRef {
	const prefix = "sha256:"
	if i := strings.Index(ref, prefix); i >= 0 {
		if cut := i + len(prefix) + 12; cut < len(ref) {
			return imageRef{ref[:cut], ref[cut:]}
		}
	}
	return imageRef{ref, ""}
}

// imageName is what an image is called in a list: its first tag, else its ID.
func imageName(img imageRow) string {
	if len(img.Tags) > 0 {
		return img.Tags[0]
	}
	return img.ID
}

func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

// shortImage is an image ID as the pages show it on every engine: Docker writes
// "sha256:" before the digest and Podman does not.
func shortImage(id string) string { return shortID(strings.TrimPrefix(id, "sha256:")) }

func toJSON(v any) template.JS {
	data, err := json.Marshal(v)
	if err != nil {
		return "null"
	}
	return template.JS(data)
}

// rawJSON converts a json.RawMessage to a display string.
func rawJSON(v json.RawMessage) string {
	if len(v) == 0 {
		return ""
	}
	// If it's a plain string, unwrap quotes.
	var s string
	if err := json.Unmarshal(v, &s); err == nil {
		return s
	}
	return string(v)
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

// parseTemplates returns the production embedded templates. They never change, so
// a process parses them once, however many handlers its tests make.
var parseTemplates = sync.OnceValues(func() (*templateSet, error) {
	return parseTemplatesFS(templateFS)
})

// parseTemplatesFS parses templates from the supplied source filesystem.
func parseTemplatesFS(source fs.FS) (*templateSet, error) {
	if source == nil {
		return nil, fmt.Errorf("template source: %w", fs.ErrInvalid)
	}
	ts := &templateSet{
		partials: make(map[string]*template.Template),
		pages:    make(map[string]*template.Template),
		funcs:    funcMap,
	}

	// Read layout
	layoutBytes, err := fs.ReadFile(source, "templates/layout.html")
	if err != nil {
		return nil, fmt.Errorf("read layout: %w", err)
	}

	// Read all partials
	partialGlob, _ := fs.Glob(source, "templates/partials/*.html")
	partialSrcs := map[string]string{}
	for _, p := range partialGlob {
		data, err := fs.ReadFile(source, p)
		if err != nil {
			return nil, fmt.Errorf("read partial %s: %w", p, err)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(p, "templates/partials/"), ".html")
		partialSrcs[name] = string(data)
	}

	// Shared ui/* components are available to every page and partial.
	uiGlob, _ := fs.Glob(source, "templates/ui/*.html")
	uiSrcs := map[string]string{}
	for _, p := range uiGlob {
		data, err := fs.ReadFile(source, p)
		if err != nil {
			return nil, fmt.Errorf("read ui component %s: %w", p, err)
		}
		uiSrcs[p] = string(data)
	}
	addUI := func(t *template.Template) error {
		for p, src := range uiSrcs {
			if _, err := t.New(p).Parse(src); err != nil {
				return fmt.Errorf("parse ui component %s: %w", p, err)
			}
		}
		return nil
	}

	// Parse partials as standalone templates
	for name, src := range partialSrcs {
		t, err := template.New(name).Funcs(funcMap).Parse(src)
		if err != nil {
			return nil, fmt.Errorf("parse partial %s: %w", name, err)
		}
		if err := addUI(t); err != nil {
			return nil, err
		}
		ts.partials[name] = t
	}

	// Parse page templates (each includes layout + itself)
	pagePaths, _ := fs.Glob(source, "templates/**/*.html")
	rootPages, _ := fs.Glob(source, "templates/*.html")
	pagePaths = append(pagePaths, rootPages...)

	for _, p := range pagePaths {
		if strings.Contains(p, "partials/") || strings.HasPrefix(p, "templates/ui/") || p == "templates/layout.html" {
			continue
		}
		data, err := fs.ReadFile(source, p)
		if err != nil {
			return nil, fmt.Errorf("read page %s: %w", p, err)
		}
		// Each page template is parsed together with the layout so that
		// {{template "layout.html" .}} works.
		t, err := template.New("layout.html").Funcs(funcMap).Parse(string(layoutBytes))
		if err != nil {
			return nil, fmt.Errorf("parse layout for %s: %w", p, err)
		}
		if err := addUI(t); err != nil {
			return nil, err
		}
		if _, err := t.New(p).Parse(string(data)); err != nil {
			return nil, fmt.Errorf("parse page %s: %w", p, err)
		}
		key := strings.TrimPrefix(p, "templates/")
		ts.pages[key] = t
	}

	return ts, nil
}

// render writes a full-page template response.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, page string, data any) {
	ts, err := h.templates()
	if err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	t, ok := ts.pages[page]
	if !ok {
		http.Error(w, "template not found: "+page, http.StatusInternalServerError)
		return
	}
	if h.dev {
		// A live edit can parse but fail during execution. Do not commit a
		// successful response (or partial markup) until execution succeeds.
		var body bytes.Buffer
		if err := t.Execute(&body, h.withGlobalTemplateData(r, data)); err != nil {
			http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = body.WriteTo(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.Execute(w, h.withGlobalTemplateData(r, data)); err != nil {
		// Response already started; log and return
		fmt.Fprintf(w, "\n<!-- template error: %s -->", err)
	}
}

func (h *Handler) withGlobalTemplateData(r *http.Request, data any) any {
	runtimeEngine := h.engine
	if runtimeEngine == "" {
		runtimeEngine = "docker"
	}
	if page, ok := data.(runtimePageData); ok {
		page.setRuntimeEngine(runtimeEngine)
		page.setEngineState(h.ownEngineState(r.Context()))
		if h.agent != nil && h.agent.Dill() != nil {
			page.setTarget(h.agent.Dill().TargetIdentity())
		}
	}
	if page, ok := data.(hostsPageData); ok {
		page.setHosts()
	}
	if page, ok := data.(scopedPageData); ok {
		if s, known := h.scopeOf(r); known {
			page.setScope(s)
		}
	}
	if page, ok := data.(interface{ setMay(may) }); ok {
		page.setMay(mayOf(r))
	}
	if page, ok := data.(authPageData); ok && h.auth != nil {
		page.setAuth(h.auth.CSRFFor(r), h.auth.User(r), h.auth.Enabled())
	}
	if page, ok := data.(interface{ setProvider(on, person bool) }); ok && h.auth != nil {
		page.setProvider(h.auth.OIDCEnabled(), h.auth.Person(r) != "")
	}
	return data
}

// ownEngineState is the header's word for this machine's engine, from what
// Brine's own agent last described. Without a description it is unknown, never
// working.
func (h *Handler) ownEngineState(ctx context.Context) engineState {
	if host, ok := h.localHost(ctx); ok {
		switch v := buildHostView(host); {
		case v.EngineKnown:
			return engineState{Tone: "ok", Label: "Working"}
		case v.EngineDown:
			return engineState{Tone: "err", Label: "Unavailable"}
		}
	}
	return engineState{Tone: "unknown", Label: "Unknown"}
}

// renderPartial writes an HTML fragment from the partials map.
func (h *Handler) renderPartial(w http.ResponseWriter, r *http.Request, name string, data any) {
	ts, err := h.templates()
	if err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	t, ok := ts.partials[name]
	if !ok {
		http.Error(w, "partial not found: "+name, http.StatusInternalServerError)
		return
	}
	if h.dev {
		var body bytes.Buffer
		if err := t.Execute(&body, data); err != nil {
			http.Error(w, "partial error: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = body.WriteTo(w)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.Execute(w, data); err != nil {
		fmt.Fprintf(w, "<!-- partial error: %s -->", err)
	}
}
