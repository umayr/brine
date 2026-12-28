package webhooks

import (
	"bytes"
	"cmp"
	_ "embed"
	"fmt"
	"html/template"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Appearance is what of Settings, Appearance an e-mail can follow. An empty
// Theme follows the reader's, and an empty Accent is the usual one.
type Appearance struct {
	Theme  string `json:"theme,omitempty"`
	Accent string `json:"accent,omitempty"`
}

var accents = []string{"sage", "glacier", "lilac", "sand", "rose", "graphite"}

// known keeps what is one of the choices, as neither is shown or sent on.
func (a Appearance) known() Appearance {
	if a.Theme != "light" && a.Theme != "dark" {
		a.Theme = ""
	}
	if !slices.Contains(accents, a.Accent) {
		a.Accent = ""
	}
	return a
}

type mailTone string

const (
	toneOK      mailTone = "ok"
	toneWarn    mailTone = "warn"
	toneErr     mailTone = "err"
	toneInfo    mailTone = "info"
	toneUnknown mailTone = "unknown"
)

// mailColors are one theme's colours. They come from the UI's theme file, and
// are the reader's own where that says nothing.
type mailColors struct {
	Page, Panel, Line, Text, Muted, Accent, OnAccent template.CSS
	OK, Warn, Err, Info                              template.CSS
}

var (
	cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRule    = regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)
	cssValue   = regexp.MustCompile(`(--[a-z0-9-]+)\s*:\s*([^;]+);`)
	cssVar     = regexp.MustCompile(`^var\(\s*(--[a-z0-9-]+)\s*(?:,\s*(.+))?\)$`)
	cssHex     = regexp.MustCompile(`^#[0-9a-fA-F]{3,8}$`)
)

// themeColors are what a browser with this theme and accent would show for the
// UI's semantic tokens.
func themeColors(css, theme, accent string) mailColors {
	applies := []string{":root", `:root[data-theme="` + theme + `"]`, `:root[data-accent="` + accent + `"]`}
	values := map[string]string{}
	for _, rule := range cssRule.FindAllStringSubmatch(cssComment.ReplaceAllString(css, ""), -1) {
		if !slices.ContainsFunc(strings.Split(rule[1], ","), func(selector string) bool {
			// What precedes the first rule, such as an import, is not part of it.
			selector = selector[strings.LastIndex(selector, ";")+1:]
			return slices.Contains(applies, strings.TrimSpace(selector))
		}) {
			continue
		}
		for _, v := range cssValue.FindAllStringSubmatch(rule[2], -1) {
			values[v[1]] = strings.TrimSpace(v[2])
		}
	}
	color := func(name, fallback string) template.CSS {
		value := values[name]
		// A few steps reach any token, and a loop ends.
		for range 8 {
			m := cssVar.FindStringSubmatch(value)
			if m == nil {
				break
			}
			value = cmp.Or(values[m[1]], m[2])
		}
		if cssHex.MatchString(value) {
			return template.CSS(value)
		}
		return template.CSS(fallback)
	}
	return mailColors{
		Page: color("--surface-bg", "Canvas"), Panel: color("--surface-panel", "Canvas"), Line: color("--line-subtle", "GrayText"),
		Text: color("--text-default", "CanvasText"), Muted: color("--text-muted", "GrayText"),
		Accent: color("--accent", "LinkText"), OnAccent: color("--text-on-accent", "Canvas"),
		OK: color("--status-ok", "CanvasText"), Warn: color("--status-warn", "CanvasText"),
		Err: color("--status-err", "CanvasText"), Info: color("--status-info", "CanvasText"),
	}
}

func (c mailColors) tone(t mailTone) template.CSS {
	switch t {
	case toneOK:
		return c.OK
	case toneWarn:
		return c.Warn
	case toneErr:
		return c.Err
	case toneInfo:
		return c.Info
	}
	return c.Muted
}

type mailRow struct {
	Who, Detail, State, Link, Open string
	Tone                           mailTone
	Color                          template.CSS
}

type mailPage struct {
	Subject, Destination, Settings, More, MoreLink, Scheme string
	Rows                                                   []mailRow
	C                                                      mailColors
	// Dark, when set, is for a reader whose system is dark.
	Dark *mailColors
}

//go:embed alerts_mail.html
var mailHTML string

var mailTemplate = template.Must(template.New("mail").Funcs(template.FuncMap{
	"tone": mailColors.tone,
}).Parse(mailHTML))

// mailSubject says what one alert is, and how many there are of more.
func mailSubject(m alertMessage) string {
	if len(m.Lines) != 1 {
		return fmt.Sprintf("Brine: %d alerts", len(m.Lines))
	}
	l := m.Lines[0]
	about := l.who
	if about == "" {
		about = l.Text
	}
	return clip("Brine: "+l.state+" · "+about, 120)
}

func mailOpen(link string) string {
	switch {
	case strings.Contains(link, "/stacks/"):
		return "Open the stack"
	case strings.Contains(link, "/hosts/"):
		return "Open the host"
	}
	return "Open in Brine"
}

func mailBody(d savedDestination, theme string, m alertMessage) mailPage {
	look := d.Look.known()
	page := mailPage{Subject: mailSubject(m), Destination: d.Name, Scheme: "light dark"}
	if d.Origin != "" {
		page.Settings = d.Origin + "/settings/alerts"
	}
	first := look.Theme
	if first == "" {
		first = "light"
		dark := themeColors(theme, "dark", look.Accent)
		page.Dark = &dark
	} else {
		page.Scheme = first
	}
	page.C = themeColors(theme, first, look.Accent)
	for i, l := range m.Lines {
		if i == maxAlertLines {
			page.More, page.MoreLink = fmt.Sprintf("And %d more.", len(m.Lines)-i), m.Link
			break
		}
		who, detail := l.who, l.detail
		if who == "" {
			who, detail = "Brine", l.Text
		}
		if !l.named {
			detail = upperFirst(detail)
		}
		page.Rows = append(page.Rows, mailRow{Who: who, Detail: detail, State: l.state, Tone: l.tone,
			Color: page.C.tone(l.tone), Link: l.Link, Open: mailOpen(l.Link)})
	}
	return page
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// mailMessage is the message as sent, as text and as HTML. Names are in the
// encoded parts, and in the subject, which is encoded where it needs to be.
func mailMessage(d savedDestination, theme string, m alertMessage, at time.Time) []byte {
	settings := d.Mail
	var b, parts bytes.Buffer
	body := multipart.NewWriter(&parts)
	part := func(kind string, content []byte) {
		w, _ := body.CreatePart(textproto.MIMEHeader{"Content-Type": {kind + "; charset=utf-8"}, "Content-Transfer-Encoding": {"quoted-printable"}})
		q := quotedprintable.NewWriter(w)
		_, _ = q.Write(content)
		_ = q.Close()
	}
	text := m.Text
	if m.Link != "" {
		text += "\n\n" + m.Link
	}
	text += "\n\n--\nSent by Brine to " + d.Name + "."
	if d.Origin != "" {
		text += " Change what it is told in Settings, Alerts:\n" + d.Origin + "/settings/alerts"
	}
	part("text/plain", []byte(text+"\n"))
	var page bytes.Buffer
	// The text part says it all, should the page ever fail.
	if mailTemplate.Execute(&page, mailBody(d, theme, m)) == nil {
		part("text/html", page.Bytes())
	}
	_ = body.Close()

	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }
	header("Date", at.Format(time.RFC1123Z))
	header("From", "Brine <"+settings.From+">")
	header("To", "<"+strings.Join(settings.To, ">,\r\n <")+">")
	// A name that is not plain words is encoded, so it adds no header.
	header("Subject", strings.ReplaceAll(mime.QEncoding.Encode("utf-8", mailSubject(m)), "?= =?", "?=\r\n =?"))
	header("Message-ID", "<"+newID("")+"@"+settings.From[strings.LastIndex(settings.From, "@")+1:]+">")
	header("Auto-Submitted", "auto-generated")
	header("MIME-Version", "1.0")
	header("Content-Type", `multipart/alternative; boundary="`+body.Boundary()+`"`)
	b.WriteString("\r\n")
	b.Write(parts.Bytes())
	return b.Bytes()
}
