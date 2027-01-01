//go:build linux || darwin

package server

import (
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/testutil"
)

// saves writes a file of app as a save does, which keeps what was there and what
// is there then.
func (rig *levelRig) saves(name, text string) {
	rig.t.Helper()
	saved := rig.s.versions.Saving(rig.t.Context(), "app", auth.LocalOwner, history.Browser)
	testutil.OK(rig.t, rig.stacks.WriteFile("app", name, text))
	saved()
}

// area is the text that the editor of the tab is filled with for the file.
func area(page, name string) string {
	m := regexp.MustCompile(`(?s)<textarea [^>]*data-file="` + regexp.QuoteMeta(name) + `"[^>]*>\n(.*?)</textarea>`).FindStringSubmatch(page)
	if m == nil {
		return "(no editor)"
	}
	return html.UnescapeString(m[1])
}

// An outdated proposal is put onto the files as they are now, so that proposing
// it again takes nothing of others out.
func TestAnOutdatedProposalKeepsWhatOthersSaved(t *testing.T) {
	t.Parallel()
	const asks = `data-ask="Propose" hx-confirm="The stack's files changed since. Lines saved since are removed."`
	const tab = "/stacks/local/app?tab=compose"
	for name, end := range map[string]string{"LF": "\n", "CRLF": "\r\n"} {
		t.Run(name, func(t *testing.T) {
			rig := newLevelRig(t)
			lines := func(first, last string) string {
				return strings.ReplaceAll(proposeRecipe(first)+"// a\n// b\n// c\n// d\n"+last, "\n", end)
			}
			rig.saves("compose.pkl", lines(`"example.test/web:1"`, ""))
			ola := rig.with("ola", "app", auth.LevelPropose)
			// The page sends "\n".
			sends := func(text string) url.Values {
				return url.Values{"base": {rig.base("app")}, "file:compose.pkl": {strings.ReplaceAll(text, "\r\n", "\n")}}
			}
			if w := rig.proposes(ola, "app", "", sends(lines(`"example.test/web:2"`, ""))); w.Header().Get("HX-Redirect") == "" {
				t.Fatal(w.Body)
			}
			rig.saves("compose.pkl", lines(`"example.test/web:1"`, "// the owner's\n"))

			_, page := rig.read(ola, tab)
			want := lines(`"example.test/web:2"`, "// the owner's\n")
			if got := area(page, "compose.pkl"); strings.ReplaceAll(got, "\r\n", "\n") != strings.ReplaceAll(want, "\r\n", "\n") {
				t.Fatalf("the editor has %q", got)
			}
			if !strings.Contains(page, `data-propose-word>Outdated<`) || strings.Contains(page, asks) || strings.Contains(page, ">- // the owner's") {
				t.Error("it is not the author's difference alone, or it asks")
			}
			if w := rig.proposes(ola, "app", "", sends(area(page, "compose.pkl"))); w.Header().Get("HX-Redirect") == "" {
				t.Fatal(w.Body)
			}
			if w := rig.accept(rig.open()[0].ID); w.Code != 303 {
				t.Fatal(w.Code, w.Body)
			}
			if got := rig.source("app", "compose.pkl"); got != want {
				t.Fatalf("saved %q", got)
			}

			// A change that meets another's is theirs to decide, and is asked about.
			if w := rig.proposes(ola, "app", "", sends(lines(`"example.test/web:3"`, "// the owner's\n"))); w.Header().Get("HX-Redirect") == "" {
				t.Fatal(w.Body)
			}
			rig.saves("compose.pkl", lines(`"example.test/web:4"`, "// the owner's\n"))
			_, page = rig.read(ola, tab)
			if !strings.Contains(page, asks) || !strings.Contains(area(page, "compose.pkl"), "example.test/web:3") {
				t.Error("it does not ask, or their text is gone")
			}
		})
	}
}

// A proposal that the check finds wrong is kept, and its page asks for the check.
func TestAProposalsPageChecksIt(t *testing.T) {
	t.Parallel()
	rig := newLevelRig(t)
	ola := rig.with("ola", "app", auth.LevelPropose)
	const tab = "/stacks/local/app?tab=compose"
	if _, page := rig.read(ola, tab); strings.Contains(page, "data-propose-kept") {
		t.Error("a check without a proposal")
	}
	w := rig.proposes(ola, "app", "", rig.form("app", "broken", map[string]string{"compose.pkl": "not pkl {"}))
	if w.Header().Get("HX-Redirect") == "" {
		t.Fatal(w.Body)
	}
	if _, page := rig.read(ola, tab); !strings.Contains(page, "data-propose-kept") {
		t.Error("the page does not ask")
	}
	kept := func(form url.Values) (int, string) {
		form.Set("kept", "1")
		w := rig.proposes(ola, "app", "check", form)
		return w.Code, w.Body.String()
	}
	form := rig.form("app", "broken", map[string]string{"compose.pkl": "not pkl {"})
	asked := rig.proposes(ola, "app", "check", form).Body.String()
	if code, body := kept(form); code != http.StatusOK || body != asked || body == "" {
		t.Error("not in Validate's words:", code, body)
	}
	// A check that cannot run says nothing.
	form.Set("base", "gone")
	if code, body := kept(form); code != http.StatusNoContent || body != "" {
		t.Error("it says something:", code, body)
	}
}

// What is sent once an access change ended the session is refused, and the audit
// log names who sent it.
func TestTheAuditNamesWhoseAccessChanged(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		level  auth.Level
		send   func(*levelRig, principal) int
		action string
	}{
		"a proposal": {auth.LevelPropose, func(rig *levelRig, p principal) int {
			return rig.proposes(p, "app", "", rig.form("app", "late", map[string]string{"compose.pkl": "// late\n"})).Code
		}, "draft.propose"},
		"a save": {auth.LevelEdit, func(rig *levelRig, p principal) int {
			r := rig.post(p, "/web/stacks/local/app/files/compose.pkl", url.Values{"pkl_content": {"// late\n"}})
			r.Method = http.MethodPut
			return rig.send(r).Code
		}, "stack.file.write"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newLevelRig(t)
			ola := rig.with("ola", "app", c.level)
			was := rig.source("app", "compose.pkl")
			rig.people.give(rig.t, "ola", rig.lineOn("app", auth.LevelDeploy))
			if code := c.send(rig, ola); code < 300 {
				t.Fatal("let in:", code)
			}
			if rig.source("app", "compose.pkl") != was || len(rig.open()) != 0 {
				t.Fatal("changed")
			}
			named := func(actor string) bool {
				rig.s.audit.Flush()
				log, err := rig.s.audit.Read("", 0, 200)
				testutil.OK(t, err)
				for _, e := range log.Entries {
					if e.Action == c.action && e.Result == audit.ResultRefused && e.Actor == actor {
						return true
					}
				}
				return false
			}
			if !named("sso:ola") {
				log, _ := rig.s.audit.Read("", 0, 20)
				t.Errorf("not named: %+v", log.Entries)
			}
			// A cookie that no session had names nobody.
			c.send(rig, principal{&http.Cookie{Name: auth.SessionCookie, Value: "made-up"}, ola.csrf})
			if !named(audit.Anonymous) {
				t.Error("a made-up cookie is not anonymous")
			}
		})
	}
}
