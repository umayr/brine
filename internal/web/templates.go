package web

import (
	"bytes"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"regexp"
	"strings"
	"sync"

	gitpkg "github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/pkl"
)

//go:embed templates
var templateFS embed.FS

// templateSet has the pages, such as "stacks/index.html", and the parts that are
// answered alone, such as "stack-inventory".
type templateSet map[string]*template.Template

var funcMap = template.FuncMap{
	"dict":             dict,
	"crumbs":           crumbs,
	"icon":             icon,
	"static":           staticURL,
	"markKind":         markKind,
	"levelName":        levelName,
	"noticeLevel":      noticeLevel,
	"settingsMenu":     settingsMenu,
	"checksShown":      checksShown,
	"unchecked":        unchecked,
	"pips":             pips,
	"meter":            meter,
	"attr":             attr,
	"join":             func(words []string) string { return strings.Join(words, ", ") },
	"volumeSearch":     volumeSearch,
	"partID":           partID,
	"formatBytes":      formatBytes,
	"draftWord":        draftWord,
	"describePlanPort": describePlanPort,
	"isPlanPort":       func(field string) bool { return strings.HasPrefix(field, "port.") },
	"rawJSON":          rawJSON,
	"stamp":            timeStamp,
	"dated":            dated,
	"shortID":          shortID,
	"shortImage":       shortImage,
	"personName":       personName,
	"containerClass":   classifyContainer,
	"containerHealth":  containerHealth,
	"restartCount":     restartCount,
	"containerAddress": func(labels map[string]string) stackAddress { return serviceAddress(labels[addressLabel], nil) },
	"toJSON":           toJSON,
	"imageName":        imageName,
	"imageRef":         splitImageRef,
	"breakName":        breakName,
	"dillSchema":       func() string { return pkl.SchemaURI },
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
var parseTemplates = sync.OnceValues(func() (templateSet, error) {
	return parseTemplatesFS(templateFS)
})

// scriptNonce stands in the scripts of the parsed templates for the nonce each
// page is given. Only a script written in a template has it.
var scriptNonce = rand.Text()

func withNonce(src []byte) string {
	return strings.NewReplacer("<script>", `<script nonce="`+scriptNonce+`">`, `<script type="module">`, `<script type="module" nonce="`+scriptNonce+`">`).Replace(string(src))
}

// components are the shared ui/* templates that pages and partials draw with.
type components struct {
	files map[string]string // each file's source, by path
	home  map[string]string // the file a template is defined in
}

var (
	templateDefined = regexp.MustCompile(`{{-?\s*(?:define|block)\s+"([^"]+)"`)
	templateDrawn   = regexp.MustCompile(`{{-?\s*(?:template|block)\s+"([^"]+)"`)
)

func readComponents(source fs.FS) (components, error) {
	c := components{files: map[string]string{}, home: map[string]string{}}
	paths, _ := fs.Glob(source, "templates/ui/*.html")
	for _, p := range paths {
		data, err := fs.ReadFile(source, p)
		if err != nil {
			return c, fmt.Errorf("read ui component %s: %w", p, err)
		}
		c.files[p] = withNonce(data)
		for _, m := range templateDefined.FindAllStringSubmatch(c.files[p], -1) {
			c.home[m[1]] = p
		}
	}
	return c, nil
}

// addTo parses into t the components that sources draw, and those that these
// draw in turn. All of them in every page would take ten times the memory.
func (c components) addTo(t *template.Template, sources ...string) error {
	added := map[string]bool{}
	for len(sources) > 0 {
		src := sources[0]
		sources = sources[1:]
		for _, m := range templateDrawn.FindAllStringSubmatch(src, -1) {
			p := c.home[m[1]]
			if p == "" || added[p] {
				continue
			}
			added[p] = true
			if _, err := t.New(p).Parse(c.files[p]); err != nil {
				return fmt.Errorf("parse ui component %s: %w", p, err)
			}
			sources = append(sources, c.files[p])
		}
	}
	return nil
}

// parseTemplatesFS parses templates from the supplied source filesystem.
func parseTemplatesFS(source fs.FS) (templateSet, error) {
	if source == nil {
		return nil, fmt.Errorf("template source: %w", fs.ErrInvalid)
	}
	ts := templateSet{}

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

	ui, err := readComponents(source)
	if err != nil {
		return nil, err
	}

	// Parse partials as standalone templates
	for name, src := range partialSrcs {
		t, err := template.New(name).Funcs(funcMap).Parse(src)
		if err != nil {
			return nil, fmt.Errorf("parse partial %s: %w", name, err)
		}
		if err := ui.addTo(t, src); err != nil {
			return nil, err
		}
		ts[name] = t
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
		t, err := template.New("layout.html").Funcs(funcMap).Parse(withNonce(layoutBytes))
		if err != nil {
			return nil, fmt.Errorf("parse layout for %s: %w", p, err)
		}
		if err := ui.addTo(t, string(layoutBytes), string(data)); err != nil {
			return nil, err
		}
		if _, err := t.New(p).Parse(withNonce(data)); err != nil {
			return nil, fmt.Errorf("parse page %s: %w", p, err)
		}
		ts[strings.TrimPrefix(p, "templates/")] = t
	}

	return ts, nil
}

// render answers with what a template makes of data, once it is whole: one that
// fails half way is an error, never the first half of a page. The data of a page
// has a head.
func (h *Handler) render(w http.ResponseWriter, name string, data any) {
	h.answer(w, nil, name, data)
}

// renderPacked is render, gzipped for a browser that takes it. It is only for a
// part of a page that shows no secret (pack says why), answered before anything
// else was written.
func (h *Handler) renderPacked(w http.ResponseWriter, r *http.Request, name string, data any) {
	h.answer(w, r, name, data)
}

func (h *Handler) answer(w http.ResponseWriter, r *http.Request, name string, data any) {
	var body bytes.Buffer
	ts, err := h.templates()
	if err == nil {
		if t := ts[name]; t == nil {
			err = errors.New(name + " not found")
		} else {
			err = t.Execute(&body, data)
		}
	}
	if err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	nonce := rand.Text()
	w.Header().Set("Content-Security-Policy", httpx.ContentPolicy(nonce))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	out := bytes.ReplaceAll(body.Bytes(), []byte(scriptNonce), []byte(nonce))
	if r != nil {
		out = h.pack(w, r, out)
	}
	_, _ = w.Write(out)
}

// ownEngineState is what the header says of this machine's engine, from what
// Brine's own agent last described. Without a description it is unknown, never
// working.
func (h *Handler) ownEngineState(ctx context.Context) engineState {
	if host, ok := h.localHost(ctx); ok {
		switch v := buildHostView(host); {
		case v.EngineKnown:
			return engineState{Tone: "ok", Label: "Working"}
		case v.EngineDown:
			return engineState{Tone: "err", Label: "Unavailable", Why: "Brine's own agent cannot reach the engine."}
		}
	}
	return engineState{Tone: "unknown", Label: "Unknown", Why: "Brine's own agent has not said how the engine is."}
}
