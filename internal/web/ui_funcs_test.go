package web

import (
	"bytes"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosts"
	"html/template"
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

func TestDict(t *testing.T) {
	m, err := dict("a", 1, "b", "two")
	if err != nil || m["a"] != 1 || m["b"] != "two" || len(m) != 2 {
		t.Fatalf("dict = %v, %v", m, err)
	}
	if m, err := dict(); err != nil || len(m) != 0 {
		t.Fatalf("empty dict = %v, %v", m, err)
	}
	if _, err := dict("a"); err == nil || !strings.Contains(err.Error(), "odd") {
		t.Fatalf("odd arguments error = %v", err)
	}
	if _, err := dict(1, "x"); err == nil || !strings.Contains(err.Error(), "string") {
		t.Fatalf("non-string key error = %v", err)
	}
}

func TestIcon(t *testing.T) {
	out, err := icon("plus")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`<svg class="ui-icon"`, `aria-hidden="true"`, `viewBox="0 0 24 24"`, `<path `} {
		if !strings.Contains(string(out), want) {
			t.Errorf("icon svg missing %q: %s", want, out)
		}
	}
	out, err = icon("plus", `a" onload="x`)
	if err != nil || strings.Contains(string(out), `" onload="`) {
		t.Fatalf("class must be escaped: %v %s", err, out)
	}
	if _, err := icon("no-such-icon"); err == nil || !strings.Contains(err.Error(), "no-such-icon") {
		t.Fatalf("unknown icon must be an error naming it, got %v", err)
	}
	if _, err := icon("plus", 3); err == nil {
		t.Fatal("non-string class must be an error")
	}
}

func TestUnknownIconFailsTemplateExecution(t *testing.T) {
	tpl := template.Must(template.New("x").Funcs(funcMap).Parse(`{{icon "definitely-not-an-icon"}}`))
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, nil); err == nil {
		t.Fatalf("unknown icon rendered silently: %q", buf.String())
	}
}

// Every ui/* component renders in every template set (pages and partials).
func TestUIComponentsRender(t *testing.T) {
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		data any
		want []string
	}{
		{"ui/state", map[string]any{"Tone": "ok", "Label": "Running"}, []string{`class="ui-state ui-state-ok"`, "ui-mark-ok", "Running"}},
		{"ui/state", map[string]any{"Tone": "unknown", "Label": "<b>x</b>"}, []string{"ui-state-unknown", "ui-mark-unknown", "&lt;b&gt;x&lt;/b&gt;"}},
		{"ui/button", map[string]any{"Label": "Plan", "Variant": "primary", "Icon": "play", "Kbd": "P"}, []string{`<button type="button" class="ui-button ui-button-primary"`, "<svg", "<span>Plan</span>", `aria-keyshortcuts="P"`, `<kbd class="ui-kbd" aria-hidden="true">P</kbd>`}},
		{"ui/button", map[string]any{"Label": "Open", "Href": "/stacks", "Size": "sm"}, []string{`<a class="ui-button ui-button-sm" href="/stacks"`, "Open"}},
		{"ui/button", map[string]any{"Label": "Go", "Type": "submit", "Disabled": true}, []string{`type="submit"`, " disabled>"}},
		{"ui/statebar", map[string]any{"Legend": true, "Wide": true, "Parts": []StatePart{{Tone: "ok", Label: "running", N: 3}, {Tone: "err", Label: "failed", N: 1}, {Tone: "unknown", Label: "unknown"}}}, []string{"ui-statebar ui-statebar-wide", `aria-label="3 running, 1 failed of 4"`, `style="flex:3"`, "ui-statebar-legend", "ui-sw ui-seg-err"}},
		{"ui/kbd", "G", []string{`<kbd class="ui-kbd">G</kbd>`}},
		{"ui/kbd-hint", "p", []string{`<kbd class="ui-kbd" aria-hidden="true">p</kbd>`}},
		{"ui/icon", map[string]any{"Icon": "search", "Class": "extra"}, []string{`class="ui-icon extra"`}},
		{"ui/icon", map[string]any{"Icon": "search"}, []string{`class="ui-icon"`}},
		{"ui/stack-state", StackSummary{Available: true, Total: 46, Up: 43, Tone: "warn", Label: "Degraded", Big: true, Reason: "2 of 46 containers need attention.", Parts: []StatePart{{Tone: "ok", Label: "running", N: 43}, {Tone: "err", Label: "exited", N: 3}}}, []string{"ui-state-warn", "ui-mark-wrong", "Degraded", "ui-statebar", "43 of 46 running", "2 of 46 containers need attention."}},
		{"ui/stack-state", StackSummary{Tone: "unknown", Label: "Unavailable", Reason: "Container inventory unavailable."}, []string{"ui-state-unknown", "ui-mark-unknown", "state unknown", "Container inventory unavailable."}},
		{"ui/empty", map[string]any{"Title": "No stacks", "Text": "Create one.", "Icon": "layers", "ActionLabel": "New stack", "ActionHref": "/stacks/new"}, []string{"ui-empty", "No stacks", "Create one.", `href="/stacks/new"`}},
		{"ui/attention", map[string]any{"Items": []attentionItem{{Sev: "err", Title: "media", Kind: "Degraded", Reason: "indexer exited", Href: "/stacks/media", Action: "Open"}, {Sev: "unknown", Title: "b", Href: "/b", Action: "Inspect"}}, "Summary": attentionSummary{Err: 1, Unknown: 1}},
			[]string{"2 need attention", "ui-alert ui-alert-wrong", `data-attention="err"`, `<b>1</b> failing`, "indexer exited", `aria-label="Open: media Degraded"`}},
		{"ui/attention-clear", nil, []string{"ui-okline", "ui-mark-ok", "All clear"}},
		{"ui/host-rows", map[string]any{"Full": true, "Hosts": []hostRow{{hostView: hostView{ID: "h1", Name: "media", Title: "media", Href: "/hosts/h1", Tone: "ok", Label: "Connected", Metrics: "live", HasPaired: true}, Kind: levelOK, Sentence: "Connected", Answers: true, Stacks: 2, StacksKnown: true}}}, []string{`data-host="h1"`, `data-spark="cpu"`, "Connected", `<span class="ui-host-more" role="cell">2</span>`}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "podman"}, []string{"Edit host", `value="media"`, "update", `value="deploy" checked`, `value="podman" selected`, "close to root"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "podman-rootless"}, []string{`value="podman-rootless" selected`, `data-rootless-note role="note">`, "cannot deliver secret files", `data-current-engine="podman-rootless"`, "as the user who runs it: <code>podman stop -t 200 brine-agent &amp;&amp; podman rm brine-agent</code>", "joins again as a new host"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "podman"}, []string{`data-current-engine="podman"`, "as root: <code>sudo podman stop -t 200 brine-agent &amp;&amp; sudo podman rm brine-agent</code>"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "docker", "Console": true}, []string{`name="console" value="1" data-host-console checked`, "open a shell"}},
		{"ui/host-dialog", map[string]any{"Mode": "add"}, []string{`value="docker" selected`, `data-rootless-note role="note" hidden>`}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupDisconnected, Count: "—", Message: "Not seen since Brine started"}, []string{`data-host-group="h1"`, `data-host-state="disconnected"`, "<b>media</b> <span>is disconnected · Not seen since Brine started. Containers can't be read.", `aria-label="unknown"`}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupRefused, Count: "—", Message: "This host's agent is too old; upgrade the agent."}, []string{`data-host-state="refused"`, "Refused", "<b>media</b> <span>was refused: This host&#39;s agent is too old; upgrade the agent.", `aria-label="unknown"`}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupTimeout, Count: "—", Timeout: 5}, []string{"<b>media</b> <span>didn't answer in 5 s.", "Retry"}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupLoading, Count: "—", Poll: true}, []string{"load, inventory-refresh", `aria-busy="true"`, "ui-skeleton"}},
		{"ui/host-group-row", remoteRow(hosts.Host{ID: "h1", Name: "media"}, engine.ContainerInfo{ID: "abc", Name: "web", State: "running"}, "media is read-only", false), []string{`id="hc-h1-abc"`, `aria-disabled="true"`, "media is read-only", "/hosts/h1/containers/abc"}},
		{"ui/crumbs", map[string]any{"Items": []Crumb{{"Stacks", "/stacks"}, {"homepage", ""}}}, []string{`<a href="/stacks">Stacks</a>`, `aria-current="page">homepage`, `aria-label="Breadcrumb"`}},
	}
	for _, c := range cases {
		sets := map[string]*template.Template{}
		for name, tpl := range ts.pages {
			sets["page:"+name] = tpl
			break // one page is enough: every page set is built by the same loop
		}
		for name, tpl := range ts.partials {
			sets["partial:"+name] = tpl
			break
		}
		if len(sets) != 2 {
			t.Fatalf("expected a page and a partial set, got %d", len(sets))
		}
		for label, set := range sets {
			var buf bytes.Buffer
			if err := set.ExecuteTemplate(&buf, c.name, c.data); err != nil {
				t.Fatalf("%s in %s: %v", c.name, label, err)
			}
			for _, want := range c.want {
				if !strings.Contains(buf.String(), want) {
					t.Errorf("%s in %s: missing %q in %s", c.name, label, want, buf.String())
				}
			}
		}
	}
}

func TestUIComponentsAreNotPages(t *testing.T) {
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for name := range ts.pages {
		if strings.HasPrefix(name, "ui/") {
			t.Errorf("%s was registered as a page", name)
		}
	}
	if len(ts.pages) == 0 || len(ts.partials) == 0 {
		t.Fatal("no templates parsed")
	}
}

func TestStatebarSummary(t *testing.T) {
	if got := statebarSummary(nil); got != "none" {
		t.Errorf("empty = %q", got)
	}
	if got := statebarSummary([]StatePart{{Label: "a", N: 2}, {Label: "b"}}); got != "2 a of 2" {
		t.Errorf("summary = %q", got)
	}
}

// Every icon named in a template must exist in the generated icon data.
func TestTemplateIconNamesAreKnown(t *testing.T) {
	icons, err := loadIcons()
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?:\bicon\s+|"Icon"\s+)"([a-z0-9-]+)"`)
	err = fs.WalkDir(templateFS, "templates", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(templateFS, path)
		if err != nil {
			return err
		}
		for _, m := range re.FindAllStringSubmatch(string(data), -1) {
			if _, ok := icons[m[1]]; !ok {
				t.Errorf("%s uses unknown icon %q; run npm run build:icons", path, m[1])
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestCrumbsHelper(t *testing.T) {
	got, err := crumbs("Stacks", "/stacks", "New stack", "")
	if err != nil || len(got) != 2 || got[0] != (Crumb{"Stacks", "/stacks"}) || got[1] != (Crumb{"New stack", ""}) {
		t.Fatalf("crumbs = %#v, %v", got, err)
	}
	if _, err := crumbs("odd"); err == nil {
		t.Fatal("an odd argument list must be an error")
	}
}

// A long digest is folded and the reference stays whole in the page.
func TestImageRefKeepsTheWholeReference(t *testing.T) {
	for _, ref := range []string{"nginx:1", "nginx:1@sha256:" + strings.Repeat("ab", 32), "sha256:" + strings.Repeat("cd", 32), "sha256:abcdef012345", ""} {
		got := splitImageRef(ref)
		if got.Head+got.Rest != ref || (len(ref) > 60) != (got.Rest != "") {
			t.Errorf("%q: %+v", ref, got)
		}
	}
}
