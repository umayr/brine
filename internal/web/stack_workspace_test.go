package web

import (
	"bytes"
	"regexp"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/planstate"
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
func TestEndpointLabelsAndVariableFreePlanTags(t *testing.T) {
	for _, tc := range []struct{ socket, label string }{{"/run/docker.sock", "Local"}, {"tcp://example.invalid:2376", "Network endpoint"}, {"", "Unconfirmed"}} {
		if got := target.Configured("docker", tc.socket).Location(); got != tc.label {
			t.Fatalf("selector %q: %s", tc.socket, got)
		}
	}
	s := &store.Stack{Name: "demo", Entrypoint: "a.pkl"}
	run := &dill.Runner{}
	tag, e := planstate.Tag(s, run)
	if e != nil || len(tag) != 64 {
		t.Fatal("missing tag without variable store")
	}
	other := *s
	other.Entrypoint = "b.pkl"
	next, e := planstate.Tag(&other, run)
	if e != nil || next == tag {
		t.Fatal("registration change did not invalidate tag")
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
	for reason, data := range map[string]*stackDetailData{
		"Migrate off the retired secret broker first (Variables tab)": {Stack: stack, BrokerProtected: true},
		"Update config.engine before deploying":                       {Stack: stack, EngineAlignment: engineAlignment{Blocked: true}},
	} {
		html := render(data)
		if !strings.Contains(html, `aria-describedby="deploy-disabled-reason"`) || !strings.Contains(html, `<p id="deploy-disabled-reason" class="ui-action-note">`) || !(strings.Contains(html, "Deploy unavailable: "+reason+".") || strings.Contains(html, "Deploy, Start, Stop, Restart, Down, Teardown and Delete are unavailable: "+reason+".")) {
			t.Fatalf("reason %q is not visible helper text linked to Deploy", reason)
		}
	}
	if html := render(&stackDetailData{Stack: stack}); strings.Contains(html, "deploy-disabled-reason") {
		t.Fatal("enabled Deploy must not render a disabled reason")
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

func TestProtectedStackDisablesEveryRuntimeAction(t *testing.T) {
	templates, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	render := func(protected bool) string {
		var out bytes.Buffer
		if e := templates.pages["stacks/detail.html"].Execute(&out, &stackDetailData{Stack: &store.Stack{Name: "demo"}, BrokerProtected: protected}); e != nil {
			t.Fatal(e)
		}
		return out.String()
	}
	buttons := func(html string) map[string]string {
		found := map[string]string{}
		for _, m := range regexp.MustCompile(`(?s)<button[^>]*data-stack-action[^>]*>.*?</button>`).FindAllString(html, -1) {
			for _, name := range []string{"Deploy", "Start", "Stop", "Restart", "Down", "Teardown", "Delete"} {
				if strings.Contains(m, "<span>"+name+"</span>") {
					found[name] = m
				}
			}
		}
		return found
	}
	blocked := buttons(render(true))
	open := buttons(render(false))
	for _, name := range []string{"Deploy", "Start", "Stop", "Restart", "Down", "Teardown", "Delete"} {
		reason, described := "Migrate off the retired secret broker first", "deploy-disabled-reason"
		if name == "Delete" {
			reason, described = "Migrate or remove it from the Variables tab", "delete-disabled-reason"
		}
		if b := blocked[name]; !strings.Contains(b, "disabled") || !strings.Contains(b, `aria-describedby="`+described+`"`) || !strings.Contains(b, reason) {
			t.Errorf("%s is not disabled with the reason on a protected stack: %s", name, b)
		}
		if b := open[name]; b == "" || strings.Contains(b, "disabled") {
			t.Errorf("%s is disabled on an ordinary stack: %s", name, b)
		}
	}
	if html := render(true); !strings.Contains(html, `id="delete-disabled-reason"`) || strings.Contains(render(false), "delete-disabled-reason") {
		t.Error("Delete's own reason is missing on a protected stack or shown on an ordinary one")
	}
}
