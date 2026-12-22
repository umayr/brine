package web

import (
	"bytes"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/target"
)

func TestProjectInspectionReachableWithoutPlanning(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []bool{true, false} {
		data := &stackDetailData{Stack: &store.Stack{Name: "demo"}, EngineAlignment: engineAlignment{Blocked: blocked}, StagingEnabled: true}
		var out bytes.Buffer
		if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
			t.Fatal(e)
		}
		html := out.String()
		pos := strings.Index(html, "<section id=\"project-preview\"")
		endCompose := strings.Index(html, "<section id=\"panel-Containers\"")
		if pos < 0 || strings.Count(html, "<section id=\"project-preview\"") != 1 || pos >= endCompose {
			t.Fatalf("incorrect inspection panel position when blocked=%v", blocked)
		}
		if !strings.Contains(html[pos:], "Prepare local transfer review") {
			t.Fatal("missing separate transfer control")
		}
	}
}
func TestEndpointLabels(t *testing.T) {
	for _, tc := range []struct{ socket, label string }{{"/run/docker.sock", "Local"}, {"tcp://example.invalid:2376", "Network endpoint"}, {"", "Unconfirmed"}} {
		if got := target.Configured("docker", tc.socket).Location(); got != tc.label {
			t.Fatalf("selector %q: %s", tc.socket, got)
		}
	}
}

func TestDeployDisabledReasonIsVisibleAndDescribed(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	render := func(data *stackDetailData) string {
		var out bytes.Buffer
		if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	stack := &store.Stack{Name: "demo"}
	// A mismatched engine disables Plan with its own visible-to-assistive-tech reason.
	html := render(&stackDetailData{Stack: stack, EngineAlignment: engineAlignment{Blocked: true}})
	if !strings.Contains(html, `aria-describedby="engine-disabled-reason"`) || !strings.Contains(html, `id="engine-disabled-reason"`) || !strings.Contains(html, "Plan is unavailable: update config.engine before planning.") {
		t.Fatal("the engine reason is not linked to Plan")
	}
	if html := render(&stackDetailData{Stack: stack}); strings.Contains(html, "engine-disabled-reason") {
		t.Fatal("enabled Plan must not render a disabled reason")
	}
}

func TestGitWorkingTreeStateKeepsRawDetailBehindDisclosure(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	raw := "git --git-dir=.git: chdir /synthetic/stacks/demo/repo: no such file or directory"
	data := &stackDetailData{Stack: &store.Stack{Name: "demo", Git: &store.GitSource{URL: "https://example.invalid/repo.git", Branch: "main"}}, GitState: "Unavailable", GitStateDetail: raw}
	var out bytes.Buffer
	if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
		t.Fatal(e)
	}
	html := out.String()
	if !strings.Contains(html, `<div class="stack-mono" data-git-state>Unavailable</div><details class="git-state-detail`) {
		t.Fatal("working tree headline must be the concise state")
	}
	if !strings.Contains(html, "<pre class=\"ui-raw\">"+raw+"</pre>") {
		t.Fatal("raw git detail must be preserved behind the disclosure")
	}
}

func TestStackPageHidesGitURLCredentials(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://synthetic-user:synthetic-secret@example.invalid/repo.git"
	var out bytes.Buffer
	data := &stackDetailData{Stack: &store.Stack{Name: "demo", Git: &store.GitSource{URL: url, Branch: "main", SyncError: "fatal: " + url}}}
	if e := templates.pages["stacks/detail.html"].Execute(&out, data); e != nil {
		t.Fatal(e)
	}
	if html := out.String(); strings.Count(html, "https://example.invalid/repo.git") != 3 || strings.Contains(html, "synthetic-") {
		t.Fatal("the page shows a user or password of the Git URL")
	}
}
