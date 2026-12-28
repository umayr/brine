package web

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

// appContainer is one running service of a stack, at an address and publishing
// ports, either of which may be empty.
func appContainer(stack, service, address string, ports ...string) engine.ContainerInfo {
	c := stackContainer(stack, service, "running", "Up 2 hours")
	c.Ports = ports
	if address != "" {
		c.Labels[addressLabel] = address
	}
	return c
}

func TestAddressOfAStack(t *testing.T) {
	t.Parallel()
	port, v6, other := "0.0.0.0:8989->8989/tcp", ":::8989->8989/tcp", "0.0.0.0:7878->7878/tcp"
	for name, tt := range map[string]struct {
		containers []engine.ContainerInfo
		want       stackAddress
	}{
		"one": {[]engine.ContainerInfo{appContainer("m", "plex", "plex.example.com", port, other), appContainer("m", "db", "")},
			stackAddress{URL: "https://plex.example.com", Text: "plex.example.com"}},
		"several, by name": {[]engine.ContainerInfo{appContainer("m", "sonarr", "http://nas.example:8989"), appContainer("m", "radarr", "radarr.example.com")},
			stackAddress{Apps: []stackApp{{"radarr", "https://radarr.example.com", "radarr.example.com"}, {"sonarr", "http://nas.example:8989", "nas.example:8989"}}}},
		"the same twice": {[]engine.ContainerInfo{appContainer("m", "web", "app.example.com"), appContainer("m", "api", "https://app.example.com")},
			stackAddress{URL: "https://app.example.com", Text: "app.example.com"}},
		"none": {[]engine.ContainerInfo{appContainer("m", "db", "", "0.0.0.0:53->53/udp")}, stackAddress{}},
		"bad address": {[]engine.ContainerInfo{appContainer("m", "web", "https://user:secret@example.com"), appContainer("m", "api", "javascript:alert(1)", port)},
			stackAddress{Port: ":8989"}},
		"one port":      {[]engine.ContainerInfo{appContainer("m", "web", "", port, v6), appContainer("m", "db", "")}, stackAddress{Port: ":8989"}},
		"several ports": {[]engine.ContainerInfo{appContainer("m", "web", "", port), appContainer("m", "api", "", other)}, stackAddress{}},
	} {
		if got := addressOf("m", tt.containers); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tt.want)
		}
	}
	if a := serviceAddress("", []string{other, port, v6}); a.Port != ":7878 :8989" {
		t.Errorf("a row's ports: %q", a.Port)
	}
}

func TestEachAppIsLinkedAndFoundByName(t *testing.T) {
	t.Parallel()
	rig, st := quietRig(t)
	sonarr := appContainer("media", "sonarr", "sonarr.example.com")
	rig.local.Add(sonarr)
	rig.local.Add(appContainer("media", "radarr", "radarr.example.com"))
	rig.local.Add(appContainer("media", "indexer", "", "0.0.0.0:9117->9117/tcp"))
	rig.local.Add(appContainer("tool", "web", "", "0.0.0.0:8201->80/tcp"))
	addStack(t, st, "media", "")
	addStack(t, st, "tool", "")
	far := hosttest.NewEngine("far", appContainer("far", "sonarr", "far-sonarr.example.com"), appContainer("far", "radarr", "far-radarr.example.com"))
	id, agentHandle := rig.pair("alpha", agentapi.Access_ACCESS_DEPLOY, far)
	addStack(t, st, "far", id)

	page := rig.get("/web/stacks").Body.String()
	row := stackRowOf(t, page, "media")
	for _, want := range []string{"<span>2 apps</span>", `data-v="2 apps"`, `href="https://radarr.example.com"`, `href="https://sonarr.example.com"`, "<b>sonarr</b>", `data-text="media `, " indexer radarr sonarr radarr.example.com sonarr.example.com"} {
		if !strings.Contains(row, want) {
			t.Errorf("media row lacks %q: %s", want, row)
		}
	}
	if strings.Index(row, "<b>radarr</b>") > strings.Index(row, "<b>sonarr</b>") || strings.Contains(row, "9117") {
		t.Errorf("apps out of order, or a port picked: %s", row)
	}
	if row := stackRowOf(t, page, "tool"); !strings.Contains(row, `data-tip="Port on `) || !strings.Contains(row, ">:8201</span>") || strings.Contains(row, "<a href=\"http") {
		t.Errorf("one port: %s", row)
	}

	detail := rig.get("/stacks/local/media").Body.String()
	for _, want := range []string{`data-key="o"`, "<span>2 apps</span>", `aria-label="Open sonarr, sonarr.example.com"`, "data-service-port>:9117<"} {
		if !strings.Contains(detail, want) {
			t.Errorf("stack page lacks %q", want)
		}
	}
	for _, path := range []string{"/web/containers", "/containers/" + hosttest.ContainerID("media-sonarr")} {
		if body := rig.get(path).Body.String(); !strings.Contains(body, `href="https://sonarr.example.com" target="_blank" rel="noopener noreferrer" data-container-address`) {
			t.Errorf("%s lacks the address", path)
		}
	}
	if body := rig.get("/web/palette").Body.String(); !strings.Contains(body, `"also":"indexer radarr sonarr  radarr.example.com sonarr.example.com"`) {
		t.Errorf("palette: %s", body)
	}

	// What an unreachable host last reported is still linked, as old as its row.
	agentHandle.Stop()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if h, _ := rig.lab.Manager().Get(id); !h.Connected {
			break
		}
	}
	row = stackRowOf(t, rig.get("/web/stacks").Body.String(), "far")
	for _, want := range []string{"ui-stale", `href="https://far-sonarr.example.com"`} {
		if !strings.Contains(row, want) {
			t.Errorf("silent host row lacks %q: %s", want, row)
		}
	}
}
