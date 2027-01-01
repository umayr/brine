package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	token  = "synthetic-token"
	planID = "0123456789abcdef0123456789abcdef"
)

type result struct {
	code     int
	out, err string
}

// with runs a command with that environment.
func with(t *testing.T, ctx context.Context, env map[string]string, args ...string) result {
	t.Helper()
	var out, errs bytes.Buffer
	home := env["HOME"]
	if home == "" {
		home = t.TempDir()
	}
	code := Run(ctx, args, Env{Getenv: func(k string) string { return env[k] }, Home: home, Version: "test", Dir: t.TempDir(), Out: &out, Err: &errs})
	if strings.Contains(out.String()+errs.String(), token) {
		t.Errorf("%v printed the token: %s%s", args, &out, &errs)
	}
	return result{code, out.String(), errs.String()}
}

// brine answers as a Brine and runs commands against it.
type brine struct {
	*httptest.Server
	t *testing.T
}

func serve(t *testing.T, routes map[string]http.HandlerFunc) brine {
	t.Helper()
	mux := http.NewServeMux()
	for pattern, h := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("User-Agent") != "brinectl/test" {
				t.Errorf("%s: %v", r.URL, r.Header)
			}
			h(w, r)
		})
	}
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return brine{s, t}
}

func (b brine) run(args ...string) result {
	b.t.Helper()
	return with(b.t, b.t.Context(), map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN": token}, args...)
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// cut ends the connection in the middle of an answer.
func cut(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Length", "100")
	_, _ = io.WriteString(w, "[brine] request ")
	panic(http.ErrAbortHandler)
}

func TestWrongUse(t *testing.T) {
	b := serve(t, nil)
	for _, args := range [][]string{{"nosuch"}, {"stacks", "x"}, {"status"}, {"status", "../x"}, {"status", "app"}, {"status", "local/../x"}, {"status", "../app"}, {"status", "local/a/b"}, {"apply", "local/app"}, {"apply", "local/app", "latest"},
		{"plan", "local/app", "--token=x"}, {"logs", "local/app", "--tail=-1"}, {"runs", "a/b"}, {"runs", "r1", "r2"}, {"run", "r1"}, {"restart", "local/app", "--wait"}} {
		if got := b.run(args...); got.code != exitUse || got.out != "" || !strings.HasPrefix(got.err, "error: ") {
			t.Errorf("%v: %+v", args, got)
		}
	}
	if got := b.run("status", "--json"); got.code != exitUse || !strings.Contains(got.out, `"outcome":"wrong_use"`) {
		t.Errorf("%+v", got)
	}
	for _, args := range [][]string{{"help"}, {"update", "--help"}} {
		if got := b.run(args...); got.code != 0 || !strings.Contains(got.out, "Usage: brinectl") {
			t.Errorf("%v: %+v", args, got)
		}
	}
}

func TestWhereTheAddressAndTokenComeFrom(t *testing.T) {
	b := serve(t, map[string]http.HandlerFunc{"GET /api/stacks": says(200, "null")})
	home := t.TempDir()
	write := func(name, text string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	try := func(why string, want int, env map[string]string, args ...string) {
		t.Helper()
		env["HOME"] = home
		if got := with(t, t.Context(), env, append([]string{"stacks"}, args...)...); got.code != want {
			t.Errorf("%s: %+v", why, got)
		}
	}
	file := write("token", token+"\n", 0600)
	try("nothing set", exitUse, map[string]string{})
	try("a token file", 0, map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN_FILE": file})
	try("both tokens", exitUse, map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN_FILE": file, "BRINE_TOKEN": token})
	try("no such file", exitUse, map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN_FILE": file + "x"})
	try("two lines", exitUse, map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN": token + "\nX-Other: y"})

	saved := fmt.Sprintf(`{"url":%q,"token":%q}`, b.URL, token)
	write(configFile, saved, 0600)
	try("the saved file", 0, map[string]string{})
	try("a saved token for another address", exitUse, map[string]string{"BRINE_URL": "https://elsewhere.invalid"})
	for _, mode := range []os.FileMode{0640, 0604, 0620} {
		write(configFile, saved, mode)
		try(fmt.Sprint("a file of mode ", mode), exitUse, map[string]string{})
	}
	write(configFile, `{"url":"x","tokn":"y"}`, 0600)
	try("an unknown field", exitUse, map[string]string{})

	for address, want := range map[string]int{"http://brine.invalid": exitUse, "ftp://localhost": exitUse, "https://u:p@brine.invalid": exitUse,
		"https://brine.invalid/x": exitUse, "https://brine.invalid?a=b": exitUse, "brine.invalid": exitUse, "http://localhost.brine.invalid": exitUse} {
		try(address, want, map[string]string{"BRINE_URL": address, "BRINE_TOKEN": token})
	}
	if c, err := newClient(Env{Getenv: func(k string) string {
		return map[string]string{"BRINE_URL": "http://brine.invalid/", "BRINE_TOKEN": token}[k]
	}}, true); err != nil || c.base != "http://brine.invalid" {
		t.Error("--insecure-http:", err)
	}
}

// A proxy such as Caddy speaks HTTP/2 with whoever offers it.
func TestAProxyThatSpeaksHTTP2(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Proto) }))
	s.EnableHTTP2 = true
	s.StartTLS()
	defer s.Close()
	c, err := dial("test", s.URL, token, false)
	if err != nil {
		t.Fatal(err)
	}
	c.http.Transport.(*http.Transport).TLSClientConfig.RootCAs = s.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	resp, err := c.do(t.Context(), http.MethodGet, "/api/stacks", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got, _ := io.ReadAll(resp.Body); string(got) != "HTTP/1.1" {
		t.Errorf("asked with %s", got)
	}
}

func TestARedirectIsNotFollowed(t *testing.T) {
	var reached atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer other.Close()
	to := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}
	b := serve(t, map[string]http.HandlerFunc{"/": to})
	for _, args := range [][]string{{"stacks"}, {"restart", "local/app"}, {"apply", "local/app", planID}} {
		if got := b.run(args...); got.code != exitFailed || !strings.Contains(got.err, "redirect") {
			t.Errorf("%v: %+v", args, got)
		}
	}
	if reached.Load() != 0 {
		t.Error("the other host was asked")
	}
}

const aPlan = `{"request_id":"` + planID + `","up_to_date":false,"rollback":true,"plan":{"changes":[
 {"verb":"recreate","resource":{"kind":"container","name":"app-web","service":"web"},"fields":[{"name":"image","before":"a:1","after":"a:2"},{"name":"env.KEY","before":"hidden-1","after":"hidden-2","redacted":true}]},
 {"verb":"none","resource":{"kind":"network","name":"app"}}],"hooks":[{"phase":"pre","job":"migrate"}],"jobs":[{"job":"hello","change":"changed"}],"new_field":1}}`

func TestPlan(t *testing.T) {
	b := serve(t, map[string]http.HandlerFunc{
		"POST /api/stacks/local/app/plan":  says(200, aPlan),
		"POST /api/stacks/local/same/plan": says(200, `{"up_to_date":true,"plan":{}}`),
		"POST /api/stacks/local/held/plan": says(409, `{"error":"plan was refused (agent_source_not_planned)"}`),
		"POST /api/stacks/local/slow/plan": says(504, ""),
	})
	got := b.run("plan", "local/app")
	for _, want := range []string{"recreate container app-web\n    image: a:1 -> a:2\n    env.KEY: changes (not shown)\n", "change job hello\n", "run job pre: migrate", "Plan ID: " + planID, "brinectl apply local/app " + planID} {
		if got.code != 0 || !strings.Contains(got.out, want) {
			t.Errorf("no %q: %+v", want, got)
		}
	}
	if strings.Contains(got.out, "network") {
		t.Error(got.out)
	}
	var doc planned
	if got := b.run("plan", "--json", "local/app"); json.Unmarshal([]byte(got.out), &doc) != nil || doc.RequestID != planID || len(doc.Changes) != 2 || doc.Changes[0].Service != "web" || strings.Contains(got.out, "hidden") {
		t.Errorf("%+v", got)
	}
	for stack, want := range map[string]int{"same": exitNothing, "held": exitRefused, "gone": exitRefused, "slow": exitFailed} {
		if got := b.run("plan", "local/"+stack); got.code != want {
			t.Errorf("%s: %+v", stack, got)
		}
	}
}

// Whatever becomes of the answer, a change is sent once.
func TestAChangeIsSentOnceAndItsEndIsTold(t *testing.T) {
	const sent = `{"id":"` + planID + `","state":"running"}`
	ended := func(outcome string) string {
		return `{"id":"` + planID + `","state":"ended","outcome":"` + outcome + `","reason":"why","output":["a line"]}`
	}
	for _, tc := range []struct {
		name          string
		apply, follow http.HandlerFunc
		flags         []string
		code          int
		says          string
	}{
		{"done", says(202, sent), says(200, ended("success")), nil, exitDone, "apply succeeded"},
		{"failed", says(202, sent), says(200, ended("failure")), nil, exitFailed, "apply failed (why)"},
		{"unknown at the end", says(202, sent), says(200, ended("unknown")), nil, exitUnknown, "brinectl status local/app"},
		{"never confirmed", says(202, sent), says(200, `{"state":"unconfirmed"}`), []string{"--timeout=1500ms"}, exitUnknown, "the host has not said"},
		{"Brine away", says(202, sent), says(502, "bad"), []string{"--timeout=1500ms"}, exitUnknown, "502"},
		{"token revoked", says(202, sent), says(401, `{"error":"no"}`), nil, exitUnknown, "unknown"},
		{"not followed", says(202, sent), nil, []string{"--wait=false"}, exitDone, "apply sent"},
		{"refused", says(409, `{"error":"apply was refused (files_changed)"}`), nil, nil, exitRefused, "files_changed"},
		{"Brine refuses with 503", says(503, `{"error":"No operation was started."}`), nil, nil, exitRefused, "No operation"},
		{"a proxy's 503", says(503, "busy"), nil, nil, exitUnknown, "unknown"},
		{"a proxy's 408", says(408, "slow"), nil, nil, exitUnknown, "unknown"},
		{"timed out", says(504, ""), nil, nil, exitUnknown, "unknown"},
		{"cut off", cut, nil, nil, exitUnknown, "not sent again"},
		{"no answer", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, nil, []string{"--timeout=200ms"}, exitUnknown, "in time"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			routes := map[string]http.HandlerFunc{"POST /api/stacks/local/app/apply": func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if data, _ := io.ReadAll(r.Body); string(data) != `{"request":"`+planID+`"}` {
					t.Errorf("sent %s", data)
				}
				tc.apply(w, r)
			}}
			if tc.follow != nil {
				routes["GET /api/stacks/local/app/requests/"+planID] = tc.follow
			}
			b := serve(t, routes)
			args := append([]string{"apply", "local/app", planID}, tc.flags...)
			got := b.run(args...)
			if got.code != tc.code || !strings.Contains(got.out+got.err, tc.says) || posts.Load() != 1 {
				t.Errorf("sent %d: %+v", posts.Load(), got)
			}
			var doc change
			got = b.run(append(args, "--json")...)
			if got.code != tc.code || got.err != "" || json.Unmarshal([]byte(got.out), &doc) != nil || doc.Stack != "local/app" || doc.RequestID != planID || doc.Outcome == "" {
				t.Errorf("%+v", got)
			}
		})
	}

	b := serve(t, nil)
	b.Close()
	if got := b.run("restart", "local/app"); got.code != exitFailed || !strings.Contains(got.err, "Nothing was sent") {
		t.Errorf("no connection: %+v", got)
	}
}

func TestUpdate(t *testing.T) {
	asked := make(chan string, 9)
	b := serve(t, map[string]http.HandlerFunc{
		"POST /api/stacks/{host}/{name}/update/pull": func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			asked <- r.PathValue("name") + string(data)
			switch r.PathValue("name") {
			case "app":
				says(200, aPlan)(w, r)
			case "same":
				says(200, `{"request_id":"","up_to_date":true}`)(w, r)
			default:
				cut(w, r)
			}
		},
		"POST /api/stacks/local/app/apply": says(202, `{"state":"ended","outcome":"success"}`),
	})
	if got := b.run("update", "local/app"); got.code != 0 || !strings.Contains(got.out, "a:1 -> a:2") || !strings.Contains(got.out, "update succeeded") {
		t.Errorf("%+v", got)
	}
	if got := b.run("update", "local/same", "--no-rollback"); got.code != 0 || !strings.Contains(got.out, "already up to date") {
		t.Errorf("%+v", got)
	}
	if got := b.run("update", "local/lost"); got.code != exitFailed || !strings.Contains(got.err, "Nothing was deployed") {
		t.Errorf("%+v", got)
	}
	for _, want := range []string{`app{"rollback":true}`, `same{"rollback":false}`, `lost{"rollback":true}`} {
		if got := <-asked; got != want {
			t.Errorf("asked %q, want %q", got, want)
		}
	}
	if len(asked) != 0 {
		t.Error("asked for more than three stacks")
	}
}

func TestLifecycleReadsTheAnswersEnd(t *testing.T) {
	const head = "[brine] request " + planID + "\n[brine] output [brine:done] stop complete\n"
	b := serve(t, map[string]http.HandlerFunc{
		"POST /api/stacks/local/done/stop":   says(200, head+"\n[brine:done] stop complete\n"),
		"POST /api/stacks/local/failed/stop": says(200, head+"[brine] check {\"id\":\"p\",\"status\":\"fail\",\"kind\":\"port\",\"name\":\"80\",\"detail\":\"in use\"}\n\n[brine:error] stop failed: check_failed\n"),
		"POST /api/stacks/local/lost/stop":   says(200, head+"\n[brine:unknown] stop outcome unknown: execution_unconfirmed\n"),
		"POST /api/stacks/local/short/stop":  says(200, head),
		"POST /api/stacks/local/cut/stop":    cut,
	})
	for stack, want := range map[string]int{"done": exitDone, "failed": exitFailed, "lost": exitUnknown, "short": exitUnknown, "cut": exitUnknown} {
		if got := b.run("stop", "local/"+stack); got.code != want {
			t.Errorf("%s: %+v", stack, got)
		}
	}
	if got := b.run("stop", "local/failed"); !strings.Contains(got.out, "check fail: port 80: in use") || !strings.Contains(got.out, "(check failed)") {
		t.Errorf("%+v", got)
	}
}

func TestStatusSaysWhatCouldNotBeRead(t *testing.T) {
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/stacks/local/app/requests":   says(200, `[{"id":"`+planID+`","action":"up","state":"unconfirmed"}]`),
		"GET /api/stacks/local/app/containers": says(503, `{"error":"the host is away"}`),
	})
	if got := b.run("status", "local/app"); got.code != exitFailed || !strings.Contains(got.out, "deploy "+planID+" Unknown") || !strings.Contains(got.err, "the host is away") || strings.Contains(got.out, "No containers") {
		t.Errorf("%+v", got)
	}
	if got := b.run("status", "local/app", "--json"); got.code != exitFailed || !strings.Contains(got.out, `"containers": null`) {
		t.Errorf("%+v", got)
	}
}

func TestLogs(t *testing.T) {
	const end = "event: done\ndata: stream ended\n\n"
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/stacks/local/app/containers": says(200, `[{"name":"app-web","service":"web"},{"name":"app-db","service":"db"}]`),
		"GET /api/stacks/local/app/containers/{name}/logs": func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("name") == "app-db" {
				says(200, "data: from db\n\nevent: done\ndata: the log could not be read to its end\n\n")(w, r)
				return
			}
			says(200, "data: \x1b[31mred\x1b[0m \x1b]0;title\x07 "+r.URL.RawQuery+"\n\n"+end)(w, r)
			if r.FormValue("follow") == "true" {
				w.(http.Flusher).Flush()
			}
		},
	})
	if got := b.run("logs", "local/app", "web", "--tail", "5"); got.code != 0 || got.out != `red \x1b]0;title\x07 follow=false&tail=5`+"\n" {
		t.Errorf("%+v", got)
	}
	if got := b.run("logs", "local/app"); got.code != exitFailed || !strings.Contains(got.out, "app-db | from db\n") || !strings.Contains(got.err, "to its end") {
		t.Errorf("%+v", got)
	}
	if got := b.run("logs", "local/app", "db", "--json"); got.code != exitFailed || !strings.HasPrefix(got.out, `{"container":"app-db","line":"from db"}`+"\n") || strings.Count(got.out, "\n") != 2 {
		t.Errorf("%+v", got)
	}
	if got := b.run("logs", "local/app", "cache"); got.code != exitRefused {
		t.Errorf("%+v", got)
	}
	if got := b.run("logs", "local/app", "web", "--follow"); got.code != 0 || !strings.Contains(got.out, "follow=true") {
		t.Errorf("%+v", got)
	}
}

func TestAnInterruptedChangeIsUnknown(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	b := serve(t, map[string]http.HandlerFunc{"POST /api/stacks/local/app/restart": func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}})
	if got := with(t, ctx, map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN": token}, "restart", "local/app"); got.code != exitUnknown || !strings.Contains(got.err, "interrupted") {
		t.Errorf("%+v", got)
	}
}

func TestTextIsSafeForATerminal(t *testing.T) {
	const bad = "a\x1b[2Jb\u009bc\u202ed\u2028e\rf\x7f\xff"
	if got, want := safe(bad), `a\x1b[2Jb\u009bc\u202ed\u2028e\x0df\u007f`+"\uFFFD"; got != want {
		t.Errorf("%q", got)
	}
	b := serve(t, map[string]http.HandlerFunc{"GET /api/stacks": func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": bad, "host": "\x1b]0;x\x07"}})
	}})
	for _, args := range [][]string{{"stacks"}, {"stacks", "--json"}} {
		got := b.run(args...)
		if got.code != 0 || strings.ContainsFunc(strings.ReplaceAll(got.out, "\n", ""), func(r rune) bool { return r < ' ' || unsafeRune(r) }) {
			t.Errorf("%q", got.out)
		}
	}
	var back struct{ Stacks []stack }
	if json.Unmarshal([]byte(b.run("stacks", "--json").out), &back) != nil || back.Stacks[0].Name != strings.ToValidUTF8(bad, "\uFFFD") {
		t.Errorf("%+v", back)
	}
}

// A service that says not now is told with the line it said, and only
// --stop-anyway sends that it is stopped all the same.
func TestNotNow(t *testing.T) {
	b := serve(t, map[string]http.HandlerFunc{
		"POST /api/stacks/local/web/restart": func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			switch string(body) {
			case "":
				w.WriteHeader(http.StatusConflict)
				fmt.Fprint(w, `{"error":"restart was refused","code":"not_now","asked":[{"service":"game","job":"nobody-playing","said":"2 are playing\u001b[31m"}]}`)
			case `{"stop_anyway":["game","web"]}`:
				fmt.Fprint(w, "[brine:done]\n")
			default:
				t.Errorf("body %q", body)
			}
		},
	})
	got := b.run("restart", "local/web")
	if got.code != exitRefused || !strings.Contains(got.err, "game: 2 are playing") || strings.Contains(got.err, "\u001b") {
		t.Fatalf("%+v", got)
	}
	if got = b.run("restart", "local/web", "--json"); !strings.Contains(got.out, `"asked":[{"service":"game"`) {
		t.Fatalf("%+v", got)
	}
	if got = b.run("restart", "local/web", "--stop-anyway", "game,web"); got.code != exitDone {
		t.Fatalf("%+v", got)
	}
	if got = b.run("start", "local/web", "--stop-anyway", "game"); got.code != exitUse {
		t.Fatalf("start took --stop-anyway: %+v", got)
	}
}
