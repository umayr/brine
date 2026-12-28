package web

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hosttest"
)

func TestPortOfAStackWithoutAnAddress(t *testing.T) {
	t.Parallel()
	every := []string{"0.0.0.0:8201->80/tcp", ":::8201->80/tcp"}
	loopback := []string{"127.0.0.1:8201->80/tcp"}
	link := func(url string) stackAddress { return stackAddress{URL: url, Text: ":8201"} }
	text := stackAddress{Port: ":8201"}
	here := stackAddress{Port: ":8201", Only: "only on this machine"}
	for name, tt := range map[string]struct {
		host   string // the request's Host
		header string // a header a proxy adds
		away   bool   // the stack runs on another host
		ports  []string
		want   stackAddress
	}{
		"by name":                       {host: "nas.example:7777", ports: every, want: link("http://nas.example:8201")},
		"by name without a port":        {host: "nas", ports: every, want: link("http://nas:8201")},
		"by address":                    {host: "192.0.2.7:7777", ports: every, want: link("http://192.0.2.7:8201")},
		"by IPv6 address":               {host: "[2001:db8::7]:7777", ports: every, want: link("http://[2001:db8::7]:8201")},
		"by IPv6 address without port":  {host: "[2001:db8::7]", ports: every, want: link("http://[2001:db8::7]:8201")},
		"IPv6, published on IPv4 alone": {host: "[2001:db8::7]:7777", ports: every[:1], want: text},
		"an engine that names none":     {host: "nas", ports: []string{":8201->80/tcp"}, want: link("http://nas:8201")},
		"on the address opened":         {host: "192.0.2.7:7777", ports: []string{"192.0.2.7:8201->80/tcp"}, want: link("http://192.0.2.7:8201")},
		"on another address":            {host: "192.0.2.7:7777", ports: []string{"192.0.2.8:8201->80/tcp"}, want: text},
		"on an address, by name":        {host: "nas", ports: []string{"192.0.2.7:8201->80/tcp"}, want: text},
		"loopback, at localhost":        {host: "localhost:7777", ports: loopback, want: link("http://localhost:8201")},
		"loopback, at its address":      {host: "127.0.0.1:7777", ports: loopback, want: link("http://127.0.0.1:8201")},
		"IPv6 loopback":                 {host: "[::1]:7777", ports: []string{"::1:8201->80/tcp"}, want: link("http://[::1]:8201")},
		"loopback of the other family":  {host: "127.0.0.1:7777", ports: []string{"::1:8201->80/tcp"}, want: here},
		"loopback, by name":             {host: "nas.example", ports: loopback, want: here},
		"loopback, by address":          {host: "192.0.2.7", ports: loopback, want: here},
		"loopback and every address":    {host: "nas", ports: append(loopback, "0.0.0.0:8201->80/tcp"), want: link("http://nas:8201")},
		"another host":                  {host: "nas", away: true, ports: every, want: text},
		"loopback of another host":      {host: "localhost", away: true, ports: loopback, want: stackAddress{Port: ":8201", Only: "only on alpha"}},
		"forwarded for":                 {host: "nas", header: "X-Forwarded-For", ports: every, want: text},
		"forwarded host":                {host: "nas", header: "X-Forwarded-Host", ports: every, want: text},
		"forwarded":                     {host: "nas", header: "Forwarded", ports: every, want: text},
		"loopback through a proxy":      {host: "localhost", header: "X-Forwarded-Proto", ports: loopback, want: here},
		"no host":                       {host: "", ports: every, want: text},
		"a path":                        {host: "nas/evil", ports: every, want: text},
		"a user":                        {host: "user@nas", ports: every, want: text},
		"a query":                       {host: "nas?x", ports: every, want: text},
		"a port that is none":           {host: "nas:http", ports: every, want: text},
		"markup":                        {host: `nas"><script>`, ports: every, want: text},
		"an escape":                     {host: "n%C3%A4s", ports: every, want: text},
		"a zone":                        {host: "[fe80::1%25eth0]", ports: every, want: text},
		"two hosts":                     {host: "nas,evil.example", ports: every, want: text},
		"a name too long":               {host: strings.Repeat("a.", 200) + "example", ports: every, want: text},
	} {
		r := httptest.NewRequest("GET", "/web/stacks", nil)
		r.Host = tt.host
		if tt.header != "" {
			r.Header.Set(tt.header, "198.51.100.4")
		}
		got := addressOf("m", []engine.ContainerInfo{appContainer("m", "web", "", tt.ports...)}).seenFrom(r, !tt.away, "alpha")
		got.bound = nil
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tt.want)
		}
	}
	// What the recipe names is kept, however the page was reached.
	r := httptest.NewRequest("GET", "/web/stacks", nil)
	r.Header.Set("X-Forwarded-For", "198.51.100.4")
	labelled := addressOf("m", []engine.ContainerInfo{appContainer("m", "web", "app.example.com", loopback...)}).seenFrom(r, true, "alpha")
	if want := (stackAddress{URL: "https://app.example.com", Text: "app.example.com"}); !reflect.DeepEqual(labelled, want) {
		t.Errorf("label: %+v", labelled)
	}
}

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
			stackAddress{Port: ":8989", bound: []string{"0.0.0.0"}}},
		"one port": {[]engine.ContainerInfo{appContainer("m", "web", "", port, v6), appContainer("m", "db", "")},
			stackAddress{Port: ":8989", bound: []string{"0.0.0.0", "::"}}},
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
	// The rig is opened directly, at example.com.
	if row := stackRowOf(t, page, "tool"); !strings.Contains(row, `href="http://example.com:8201" target="_blank" rel="noopener noreferrer" aria-label="Open :8201"`) {
		t.Errorf("one port: %s", row)
	}
	if head := rig.get("/stacks/local/tool").Body.String(); !strings.Contains(head, `<a class="stack-address" href="http://example.com:8201" target="_blank" rel="noopener noreferrer" data-palette-action="Open the app" data-key="o"`) {
		t.Errorf("one port, the page: %s", head)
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
	if body := rig.get("/web/palette").Body.String(); !strings.Contains(body, `"also":"web :8201"`) {
		t.Errorf("palette lacks the port: %s", body)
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
