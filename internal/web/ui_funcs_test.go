package web

import (
	"bytes"
	"html/template"
	"io/fs"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/engine"
)

func TestDict(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	tpl := template.Must(template.New("x").Funcs(funcMap).Parse(`{{icon "definitely-not-an-icon"}}`))
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, nil); err == nil {
		t.Fatalf("unknown icon rendered silently: %q", buf.String())
	}
}

// Every ui/* component renders in every template set (pages and partials).
func TestUIComponentsRender(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		data any
		want []string
	}{
		{"ui/state", map[string]any{"Tone": "ok", "Label": "Running"}, []string{`class="ui-state ui-state-ok"`, "ui-mark-ok", "Running"}},
		{"ui/state", map[string]any{"Tone": "unknown", "Label": "<b>x</b>"}, []string{"ui-state-unknown", "ui-mark-unknown", "&lt;b&gt;x&lt;/b&gt;"}},
		{"ui/deploy-steps", deployCourse{State: "running", Steps: []deployStep{{Kind: "checking", State: "done", Words: "Checked", At: "0:02"}, {Kind: "starting", State: "running", Words: "Starting <b>"}}}, []string{`aria-label="Steps" data-deploy-steps="running"`, `data-step="checking" data-state="done"`, "ui-mark-ok", "<time>0:02</time>", "ui-mark-running", "Starting &lt;b&gt;</span></li>"}},
		{"ui/kbd", "G", []string{`<kbd class="ui-kbd">G</kbd>`}},
		{"ui/kbd-hint", "p", []string{`<kbd class="ui-kbd" aria-hidden="true">p</kbd>`}},
		{"ui/stack-head-mark", stackHead{Level: "unknown", Sentence: "Container inventory unavailable; the last state is unknown."}, []string{"ui-mark-unknown", "Container inventory unavailable; the last state is unknown.", "<span data-observed hidden>"}},
		{"ui/empty", map[string]any{"Title": "No stacks", "Text": "Create one.", "Icon": "layers", "ActionLabel": "New stack", "ActionHref": "/stacks/new"}, []string{"ui-empty", "No stacks", "Create one.", `href="/stacks/new"`}},
		{"ui/attention-items", map[string]any{"Items": []attentionItem{{Sev: "err", Title: "media", Kind: "Degraded", Reason: "indexer exited", Href: "/stacks/local/media", Action: "Open"}, {Sev: "unknown", Title: "b", Href: "/b", Action: "Open"}}, "Label": "What needs you", "ID": "alert"},
			[]string{"ui-alert ui-alert-wrong", `data-attention="err"`, "ui-alert-unknown", "indexer exited", `aria-label="Open: media Degraded"`}},
		{"ui/host-rows", hostList{Full: true, Rows: []hostRow{{hostView: hostView{ID: "h1", Name: "media", Title: "media", Href: "/hosts/h1", Level: levelOK, Metrics: "live"}, Stacks: "2"}}}, []string{`data-host="h1"`, `data-spark="cpu"`, `aria-label="Connected"`, "<dt>Stacks</dt><dd>2</dd>", `aria-controls="host-h1-more"`}},
		{"ui/host-rows", hostList{Rows: []hostRow{{hostView: hostView{ID: "h1", Name: "media", Title: "media", Href: "/hosts/h1", Level: levelUnknown, Words: hostNotConnected, Metrics: "none"}, Told: true}}}, []string{`href="/hosts/h1"`, `aria-label="not connected"`}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Host": "h1", "Access": "deploy", "Engine": "podman"}, []string{"Change access or engine", `name="host" value="h1"`, "replaces the agent", `value="deploy" checked`, `value="podman" selected`, "close to root"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "podman-rootless"}, []string{`value="podman-rootless" selected`, `data-rootless-note role="note">`, "cannot deliver secret files", `data-current-engine="podman-rootless"`, "as the user who runs it: <code>podman stop -t 200 brine-agent &amp;&amp; podman rm brine-agent</code>", "joins again as a new host"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "podman"}, []string{`data-current-engine="podman"`, "as root: <code>sudo podman stop -t 200 brine-agent &amp;&amp; sudo podman rm brine-agent</code>"}},
		{"ui/host-dialog", map[string]any{"Mode": "edit", "Name": "media", "Access": "deploy", "Engine": "docker", "Console": true}, []string{`name="console" value="1" data-host-console checked`, "open a shell"}},
		{"ui/host-dialog", map[string]any{"Mode": "add"}, []string{`value="docker" selected`, `data-rootless-note role="note" hidden>`}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupDisconnected, Message: "Not seen since Brine started"}, []string{`data-host-group="h1"`, `data-host-state="disconnected"`, "ui-mark-unknown", "Not connected", "Not seen since Brine started"}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupRefused, Message: "This host's agent runs another version."}, []string{`data-host-state="refused"`, "ui-mark-wrong", "Refused", "This host&#39;s agent runs another version."}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupTimeout, Timeout: 5}, []string{"No answer", "Nothing came back in 5 s.", "Retry"}},
		{"ui/host-group", hostGroup{ID: "h1", Name: "media", State: groupLoading, Poll: true}, []string{"load, inventory-refresh", `aria-busy="true"`, "ui-skeleton"}},
		{"ui/container-tree", containerTree("h1", "media", "media", []engine.ContainerInfo{{ID: "abc", Name: "web", State: "running"}}, nil, false), []string{`id="hc-h1-abc"`, "Other tools on media", `aria-expanded="false"`, `href="/hosts/h1/containers/abc"`}},
		{"ui/crumbs", map[string]any{"Items": []Crumb{{"Stacks", "/stacks"}, {"homepage", ""}}}, []string{`<a href="/stacks">Stacks</a>`, `aria-current="page">homepage`, `aria-label="Breadcrumb"`}},
		{"ui/routine-list", routineListData{Routines: []routineRow{{ID: "r1", Name: "<b>", Summary: "4 backups", Schedule: "Off", Marks: []routineMark{{Href: "/routines/r1?run=a", Mark: "wrong", Label: "Failed"}}}}}, []string{`data-routine="r1"`, "&lt;b&gt;", `aria-label="Failed"`, "ui-mark-wrong"}},
		{"ui/routine-list", routineListData{Unreadable: true}, []string{"Saved routines not readable", "ui-alert-unknown"}},
		{"ui/rail", []railItem{{ID: "i0", Plan: "/web/p", Mark: "done", Word: "Done", State: "succeeded", Stack: "media", What: "backup", Changes: []string{"<i>"}}, {Mark: "off", Stack: "web"}}, []string{`aria-controls="i0"`, `hx-get="/web/p"`, `hx-preserve="true"`, "&lt;i&gt;", `<div class="ui-rail-row">`}},
		{"ui/rungrid", routineGrid{Runs: []routineMark{{Href: "?run=a", Label: "Done", Date: "Jan 1", Current: true}}, Rows: []routineGridRow{{Stack: "media", What: "backup", Cells: []routineMark{{Mark: "done", Label: "Done"}}}}}, []string{`<th scope="row">media</th>`, `aria-current="true"`, "ui-mark-done"}},
		{"ui/routine-panel", routinePanel{ID: "r1", CSRF: "c", Version: 2, Plan: true, Owns: true}, []string{`id="routine-plan"`, `id="routine-edit"`, `name="_csrf" value="c"`}},
		{"ui/pick-chip", map[string]any{"Name": "media", "Value": "local/media", "Field": "on-0"}, []string{`data-chip="local/media"`, `name="on-0" value="local/media"`, `aria-label="Remove media"`}},
		{"ui/pick-menu", map[string]any{"ID": "0", "N": 1, "Options": []formTarget{{Value: "local/media", Name: "media", Picked: true}}}, []string{`aria-label="Add stacks to step 1"`, `data-name="media" checked`}},
	}
	for _, c := range cases {
		out := renderPart(t, c.name, c.data)
		for _, want := range c.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s: missing %q in %s", c.name, want, out)
			}
		}
	}
}

func TestUIComponentsAreNotPages(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for name := range ts {
		if strings.HasPrefix(name, "ui/") {
			t.Errorf("%s can be answered alone", name)
		}
	}
}

// Every icon named in a template must exist in the generated icon data.
func TestTemplateIconNamesAreKnown(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	got, err := crumbs("Stacks", "/stacks", "New stack", "")
	if err != nil || len(got) != 2 || got[0] != (Crumb{"Stacks", "/stacks"}) || got[1] != (Crumb{"New stack", ""}) {
		t.Fatalf("crumbs = %#v, %v", got, err)
	}
	if _, err := crumbs("odd"); err == nil {
		t.Fatal("an odd argument list must be an error")
	}
}

func TestBreakName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"APP_DOMAIN":      "APP_<wbr>DOMAIN",
		"A_B_C":           "A_<wbr>B_<wbr>C",
		"PLAIN":           "PLAIN",
		"TRAILING_":       "TRAILING_<wbr>",
		"WITH_2_DIGITS_9": "WITH_<wbr>2_<wbr>DIGITS_<wbr>9",
	} {
		if got := string(breakName(name)); got != want {
			t.Errorf("breakName(%q) = %q, want %q", name, got, want)
		}
	}
	// Nothing that looks like markup passes through unescaped.
	if got := string(breakName("A<B")); got != "A&lt;B" {
		t.Errorf("breakName escapes markup: %q", got)
	}
}

// A long digest is folded and the reference stays whole in the page.
func TestImageRefKeepsTheWholeReference(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"nginx:1", "nginx:1@sha256:" + strings.Repeat("ab", 32), "sha256:" + strings.Repeat("cd", 32), "sha256:abcdef012345", ""} {
		got := splitImageRef(ref)
		if got.Head+got.Rest != ref || (len(ref) > 60) != (got.Rest != "") {
			t.Errorf("%q: %+v", ref, got)
		}
	}
}
