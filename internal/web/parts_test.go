package web

import (
	"bytes"
	"html/template"
	"regexp"
	"strings"
	"testing"
	"time"
)

func renderPart(t *testing.T, name string, data any) string {
	t.Helper()
	var buf bytes.Buffer
	if err := componentSet(t, name).ExecuteTemplate(&buf, name, data); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return buf.String()
}

// componentSet has one shared component, with what it draws.
func componentSet(t *testing.T, name string) *template.Template {
	t.Helper()
	ui, err := readComponents(templateFS)
	if err != nil {
		t.Fatal(err)
	}
	set := template.New("test").Funcs(funcMap)
	if err := ui.addTo(set, `{{template "`+name+`"}}`); err != nil {
		t.Fatal(err)
	}
	return set
}

func assertPart(t *testing.T, out string, want, unwanted []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(out, s) {
			t.Errorf("missing %q in %s", s, out)
		}
	}
	for _, s := range unwanted {
		if strings.Contains(out, s) {
			t.Errorf("unexpected %q in %s", s, out)
		}
	}
}

// A tone nobody mapped is never drawn as fine.
func TestMarkKinds(t *testing.T) {
	t.Parallel()
	for tone, want := range map[string]string{
		"ok": "ok", "success": "ok", "off": "off", "neutral": "off", "err": "wrong", "error": "wrong", "warn": "waiting",
		"warning": "waiting", "wrong": "wrong", "waiting": "waiting", "info": "info", "run": "running",
		"unknown": "unknown", "": "unknown", "stale": "unknown",
	} {
		if got := markKind(tone); got != want {
			t.Errorf("markKind(%q) = %q, want %q", tone, got, want)
		}
	}
}

func TestMarkPartial(t *testing.T) {
	t.Parallel()
	assertPart(t, renderPart(t, "ui/mark", map[string]any{"Kind": "wrong", "Label": "Failed"}),
		[]string{`class="ui-mark ui-mark-wrong"`, `role="img"`, `aria-label="Failed"`, `data-tip="Failed"`}, []string{"aria-hidden"})
	assertPart(t, renderPart(t, "ui/mark", map[string]any{"Kind": "ok"}), []string{`aria-hidden="true"`}, []string{"data-tip", `role="img"`})
	// A quiet fine state is the mark alone; any other state keeps its word.
	assertPart(t, renderPart(t, "ui/state", map[string]any{"Tone": "ok", "Label": "Running", "Quiet": true}), []string{`aria-label="Running"`}, []string{"ui-word"})
	assertPart(t, renderPart(t, "ui/state", map[string]any{"Tone": "unknown", "Label": "Unknown", "Quiet": true}), []string{`<span class="ui-word ui-word-unknown">Unknown</span>`}, nil)
}

func TestPipsPartial(t *testing.T) {
	t.Parallel()
	if got := strings.TrimSpace(renderPart(t, "ui/pips", pips([]pip{{State: "run", Says: "web"}}))); got != "" {
		t.Errorf("one container has no pips: %s", got)
	}
	assertPart(t, renderPart(t, "ui/pips", pips([]pip{{State: "run", Says: "web"}, {State: "run", Says: "db"}})),
		[]string{`class="ui-pips"`, "2 containers, both running", `data-tip=`}, nil)
	var many []pip
	for range 11 {
		many = append(many, pip{State: "run", Says: "w"})
	}
	// What does not run is never cut off behind what does.
	broken := []pip{}
	for range 10 {
		broken = append(broken, pip{State: "run", Says: "w"})
	}
	broken = append(broken, pip{State: "stop", Says: "s"}, pip{State: "warn", Says: "u unhealthy"}, pip{State: "err", Says: "c crashed"}, pip{State: "ok", Says: "?"})
	var shown []string
	for _, p := range pips(broken).Shown[:5] {
		shown = append(shown, p.State)
	}
	if got := strings.Join(shown, " "); got != "err warn stale stop run" {
		t.Errorf("order: %s", got)
	}
	view := pips(many)
	assertPart(t, renderPart(t, "ui/pips", view), []string{"11 containers, all running", "+3"}, nil)
	// A state nobody knows is never counted as running.
	assertPart(t, renderPart(t, "ui/pips", pips([]pip{{State: "run", Says: "web"}, {State: "ok", Says: "db"}})), []string{"2 containers: 1 running, 1 last reported", "ui-pip-stale"}, []string{"both running", "all running", "ui-pip-ok"})
}

func TestMeterPartial(t *testing.T) {
	t.Parallel()
	assertPart(t, renderPart(t, "ui/meter", meter(40, "Disk", "40%", false)), []string{`class="ui-meter`, "Disk", "40%", `width="40"`}, []string{"ui-meter-hot", "style="})
	assertPart(t, renderPart(t, "ui/meter", meter(93, "Disk", "93%", false)), []string{"ui-meter-hot"}, nil)
	assertPart(t, renderPart(t, "ui/meter", meter(93, "Disk", "93%", true)), []string{"ui-meter-stale"}, nil)
}

func TestHerePartial(t *testing.T) {
	t.Parallel()
	assertPart(t, renderPart(t, "ui/here", nil), []string{`class="ui-here"`, ">here<", "the machine Brine runs on"}, nil)
}

func TestAlertPartial(t *testing.T) {
	t.Parallel()
	attrs, err := attr("data-attention", "err", "hidden", "")
	if err != nil {
		t.Fatal(err)
	}
	out := renderPart(t, "ui/alert", map[string]any{
		"Level": "wrong", "Subject": "<b>x", "Href": "/stacks/local/x", "On": "on attic", "Text": "Degraded", "Why": `exit "1"`,
		"At": time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), "AtLabel": "read",
		"Actions": []alertAction{{Label: "Open", Href: "/stacks/local/x", Aria: "Open: x"}, {Label: "Logs", Href: "/logs"}},
		"Attr":    attrs,
	})
	assertPart(t, out, []string{
		"ui-alert ui-alert-wrong ui-alert-linked", "ui-mark-wrong", `aria-label="Wrong"`, `<a href="/stacks/local/x">&lt;b&gt;x</a>`,
		"<i>on attic</i>", "<span>Degraded</span>", "<small>read ", `datetime="2026-12-01T10:00:00Z"`,
		`class="ui-opens" aria-expanded="false" aria-controls="why-b-x-on-attic-degraded"`, `<div class="ui-alert-more" id="why-b-x-on-attic-degraded" hidden><p>exit &#34;1&#34;</p>`, `data-attention="err"`,
		"ui-button-outline", "ui-button-ghost", `aria-label="Open: x"`,
	}, []string{"<b>x"})
	if level := renderPart(t, "ui/alert", map[string]any{"Level": "unknown", "Text": "Not read"}); !strings.Contains(level, "ui-mark-unknown") || !strings.Contains(level, `aria-label="Unknown"`) || strings.Contains(level, "ui-alert-actions") || strings.Contains(level, "ui-opens") {
		t.Errorf("unknown alert: %s", level)
	}
	assertPart(t, renderPart(t, "ui/okline", "Saved"), []string{"ui-alert-done", "ui-mark-done", `aria-label="Done"`, `role="status"`, "Saved"}, nil)
	for _, name := range []string{"onclick", "style", "href", `data-x" onload="`} {
		if _, err := attr(name, "1"); err == nil {
			t.Errorf("attr(%q) was accepted", name)
		}
	}
}

func TestOpensPartial(t *testing.T) {
	t.Parallel()
	assertPart(t, renderPart(t, "ui/opens", map[string]any{"ID": "why", "Text": "<b>Not</b> connected"}),
		[]string{`<button type="button" class="ui-opens" aria-expanded="false" aria-controls="why">`, "&lt;b&gt;Not"}, nil)
	assertPart(t, renderPart(t, "ui/opens", map[string]any{"ID": "why", "Text": "Open", "Open": true}), []string{`aria-expanded="true"`}, nil)
	if a, b := partID("why", "media", nil, "Not read"), partID("why", "Media", "not  read"); a != b || !regexp.MustCompile(`^[a-z0-9-]+$`).MatchString(a) {
		t.Errorf("part IDs %q and %q", a, b)
	}
}

func TestRowPartial(t *testing.T) {
	t.Parallel()
	row := map[string]any{"For": "tries", "Label": "Tries", "Help": "Then an <alert>."}
	assertPart(t, renderPart(t, "ui/row", row),
		[]string{`<label for="tries">Tries</label>`, `aria-controls="tries-help"`, "Tries, help", `id="tries-help" hidden>Then an &lt;alert&gt;.</p>`}, []string{"ui-field-row-wrong"})
	row["Wrong"] = "Give 1 to 9."
	assertPart(t, renderPart(t, "ui/row", row), []string{`aria-expanded="true"`, `id="tries-help">`, `role="alert">Give 1 to 9.`}, []string{"hidden"})
	assertPart(t, renderPart(t, "ui/row", map[string]any{"For": "theme", "Label": "Theme", "Group": true}), []string{`<span id="theme-label">Theme</span>`}, []string{"<label", "ui-opens"})
}

func TestSaveAndFlagPartials(t *testing.T) {
	assertPart(t, renderPart(t, "ui/save", map[string]any{"Label": "Add", "Answer": "git-result"}),
		[]string{`>Add</button>`, `id="git-result" role="status"`}, []string{"ui-alert"})
	assertPart(t, renderPart(t, "ui/save", map[string]any{}), []string{`>Save</button>`}, []string{"ui-save-answer"})
	assertPart(t, renderPart(t, "ui/save", map[string]any{"Error": "Wrong password."}),
		[]string{"ui-alert-wrong", "Wrong password.", `tabindex="-1" autofocus`}, []string{"hidden"})
	assertPart(t, renderPart(t, "ui/save", map[string]any{"Title": "Allow it", "Ask": "Allow it?", "AskIf": "[name=on]"}),
		[]string{`data-confirm-title="Allow it" data-confirm="Allow it?" data-confirm-if="[name=on]"`}, nil)
	assertPart(t, renderPart(t, "ui/flag", map[string]any{"Label": "Alerts", "Line": "--webhooks-enabled"}),
		[]string{`<span class="sr-only">Alerts: </span><span>Off</span>`, `aria-expanded="false" aria-controls="alerts-off"`, `id="alerts-off" hidden`, "<code>--webhooks-enabled</code>", "data-copy"}, nil)
}

func TestNoticeLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tone, title, want string }{
		{"error", "Deploy failed", "wrong"},
		{"warning", "Outcome unknown", "unknown"},
		{"error", "Not confirmed", "unknown"},
		{"warning", "Host disconnected", "unknown"},
		{"unknown", "State", "unknown"},
		{"info", "Heads up", "info"},
		{"warn", "Old data", "waiting"},
		{"err", "Not done", "wrong"},
		{"ok", "Cleared", "done"},
		{"success", "Saved", "done"},
	} {
		if got := noticeLevel(tc.tone, tc.title); got != tc.want {
			t.Errorf("noticeLevel(%q, %q) = %q, want %q", tc.tone, tc.title, got, tc.want)
		}
	}
}

func TestAttentionLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		item attentionItem
		want string
	}{
		{attentionItem{Sev: attentionErr, Kind: "Deploy failed"}, "wrong"},
		{attentionItem{Sev: attentionUnknown, Kind: "Unavailable"}, "unknown"},
		{attentionItem{Sev: attentionWarn, Kind: "Waiting for approval"}, "waiting"},
		{attentionItem{Sev: attentionWarn, Kind: "Restarting"}, "wrong"},
	} {
		if got := tc.item.Level(); got != tc.want {
			t.Errorf("%s: level %q, want %q", tc.item.Kind, got, tc.want)
		}
	}
	items := []attentionItem{{Sev: attentionWarn, Kind: "Waiting for approval"}, {Sev: attentionUnknown}}
	if got := highestLevel(items); got != "unknown" {
		t.Errorf("unknown outranks waiting: %q", got)
	}
}
