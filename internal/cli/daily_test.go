package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// typed runs login or logout in home, with what is sent to stdin.
func typed(t *testing.T, home, in string, args ...string) result {
	t.Helper()
	var out, errs bytes.Buffer
	code := Run(t.Context(), args, Env{Getenv: func(string) string { return "" }, Home: home, Version: "test", In: strings.NewReader(in), Out: &out, Err: &errs})
	if strings.Contains(out.String()+errs.String(), token) {
		t.Errorf("%v printed the token: %s%s", args, &out, &errs)
	}
	return result{code, out.String(), errs.String()}
}

func TestLoginSavesWhatBrineTakes(t *testing.T) {
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/stacks" {
			t.Error("asked for", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			says(401, `{"error":"invalid API token"}`)(w, r)
			return
		}
		w.Header().Set("Brine-Token", "viewer")
		says(200, `[]`)(w, r)
	}))
	defer b.Close()
	home := t.TempDir()
	path := filepath.Join(home, configFile)

	// What Brine does not take is not saved, and a token is never repeated, also
	// where it is typed in the wrong place.
	for _, tc := range []struct {
		name, in string
		args     []string
		code     int
		says     string
	}{
		{"a wrong token", b.URL + "\nother\n", []string{"login"}, exitRefused, "invalid API token"},
		{"no token", b.URL + "\n", []string{"login"}, exitUse, "empty"},
		{"the token for the address", token + "\n", []string{"login"}, exitUse, "has to be like"},
		{"the token as an argument", "", []string{"login", b.URL, token}, exitUse, "use: brinectl login [ADDRESS]"},
		{"http to another machine", token + "\n", []string{"login", "http://brine.invalid"}, exitUse, "--insecure-http"},
		{"no Brine there", token + "\n", []string{"login", "http://127.0.0.1:1"}, exitFailed, "Nothing was saved"},
	} {
		if got := typed(t, home, tc.in, tc.args...); got.code != tc.code || !strings.Contains(got.err, tc.says) {
			t.Errorf("%s: %+v", tc.name, got)
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s: a file was made: %v", tc.name, err)
		}
	}

	// The address as an argument and the token from stdin, over a file that
	// others could read.
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := typed(t, home, token+"\n", "login", b.URL+"/", "--json"); got.code != 0 || got.out != "{\n  \"url\": \""+b.URL+"\",\n  \"acts_as\": \"viewer\"\n}\n" {
		t.Errorf("%+v", got)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info, err)
	}
	if left, err := os.ReadDir(filepath.Dir(path)); err != nil || len(left) != 1 {
		t.Error("left beside the file:", left, err)
	}
	if address, saved, err := savedTarget(path); err != nil || address != b.URL || saved != token {
		t.Error(address, err)
	}
	// A failed login leaves what was saved.
	typed(t, home, b.URL+"\nother\n", "login")
	if _, saved, _ := savedTarget(path); saved != token {
		t.Error("the saved login was lost")
	}

	if got := typed(t, home, "", "logout"); got.code != 0 || !strings.Contains(got.out, "Logged out") {
		t.Errorf("%+v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("still there", err)
	}
	if got := typed(t, home, "", "logout"); got.code != 0 || !strings.Contains(got.out, "no saved login") {
		t.Errorf("%+v", got)
	}
}

func TestOnlyBrinesOwnAddressNamesAStack(t *testing.T) {
	const at = "https://brine.example.com"
	for remote, want := range map[string]string{
		at + "/git/local/app.git":                             "local/app",
		at + ":443/git/nas/web.git/":                          "nas/web",
		"https://git@Brine.Example.com/git/local/a.git":       "local/a",
		"http://brine.example.com/git/local/app.git":          "",
		at + ":8443/git/local/app.git":                        "",
		"https://brine.example.com.evil/git/local/app.git":    "",
		"https://elsewhere.example.com/git/local/app.git":     "",
		at + "/git/local/app":                                 "",
		at + "/other/git/local/app.git":                       "",
		at + "/git/local/../app.git":                          "",
		at + "/git/local%2Fx/app.git":                         "",
		at + "/git/../app.git":                                "",
		at + "/git/local/app.git?x=1":                         "",
		"git@brine.example.com:git/local/app.git":             "",
		"/srv/brine.example.com/git/local/app.git":            "",
		"ssh://brine.example.com/git/local/app.git":           "",
		"file:///brine.example.com/git/local/app.git":         "",
		"https://brine.example.com@evil/git/local/app.git":    "",
		"https://evil/https://brine.example.com/git/l/a.git":  "",
		"https://brine.example.com/git/local/app.git#section": "",
	} {
		if got := stackOfRemote(at, remote); got != want {
			t.Errorf("%s: %q, want %q", remote, got, want)
		}
	}
}

// The stack that is not named is the one the folder's origin says.
func TestTheStackOfTheFolder(t *testing.T) {
	var asked atomic.Value
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/stacks/{host}/{name}/requests": func(w http.ResponseWriter, r *http.Request) {
			asked.Store(r.PathValue("host") + "/" + r.PathValue("name"))
			says(200, `[]`)(w, r)
		},
		"GET /api/stacks/{host}/{name}/containers": says(200, `[]`),
	})
	// A folder named as a stack is says nothing.
	dir := filepath.Join(t.TempDir(), "app")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatal(err, string(out))
		}
	}
	run := func(args ...string) result {
		t.Helper()
		var out, errs bytes.Buffer
		env := map[string]string{"BRINE_URL": b.URL, "BRINE_TOKEN": token}
		code := Run(t.Context(), args, Env{Getenv: func(k string) string { return env[k] }, Version: "test", Dir: dir, Out: &out, Err: &errs})
		return result{code, out.String(), errs.String()}
	}
	git("init", "-q")
	if got := run("history"); got.code != exitUse || !strings.Contains(got.err, "host/name") {
		t.Errorf("no origin: %+v", got)
	}
	git("remote", "add", "origin", b.URL+"/git/nas/web.git")
	for _, args := range [][]string{{"history"}, {"status"}} {
		if got := run(args...); got.code != 0 || asked.Load() != "nas/web" {
			t.Errorf("%v: %v %+v", args, asked.Load(), got)
		}
	}
	// A stack that is named goes before the folder's.
	if got := run("history", "local/app"); got.code != 0 || asked.Load() != "local/app" {
		t.Errorf("%+v", got)
	}
	// One argument after a stack that was left out.
	if got := run("apply", "latest"); got.code != exitUse || !strings.Contains(got.err, "brinectl plan nas/web") {
		t.Errorf("%+v", got)
	}
	if got := run("logs", "db"); got.code != exitRefused || !strings.Contains(got.err, `nas/web has no container of the service "db"`) {
		t.Errorf("%+v", got)
	}
}

func TestGoBackPicksTheDeployBeforeOrAsks(t *testing.T) {
	entry := func(id, action, state, outcome string) string {
		return `{"id":"` + strings.Repeat(id, 32) + `","action":"` + action + `","state":"` + state + `","outcome":"` + outcome + `"}`
	}
	ok := func(id, action string) string { return entry(id, action, "ended", "success") }
	for _, tc := range []struct {
		name string
		sent []string
		args []string
		code int
		to   string
	}{
		{name: "the one before", sent: []string{ok("a", "up"), ok("b", "update")}, to: "b"},
		{name: "past what changes no version", sent: []string{ok("1", "job"), ok("2", "save"), ok("a", "up"), entry("c", "up", "ended", "failure"), ok("3", "restart"), ok("b", "up")}, to: "b"},
		{name: "none before", sent: []string{ok("a", "up")}, code: exitRefused},
		{name: "after a failure", sent: []string{entry("c", "up", "ended", "failure"), ok("a", "up"), ok("b", "up")}, code: exitRefused},
		{name: "after an unknown end", sent: []string{entry("c", "up", "unconfirmed", ""), ok("a", "up"), ok("b", "up")}, code: exitRefused},
		{name: "after a down", sent: []string{ok("d", "down"), ok("a", "up"), ok("b", "up")}, code: exitRefused},
		{name: "named after a failure", sent: []string{entry("c", "up", "ended", "failure"), ok("a", "up")}, args: []string{"--to", "aaaaaaaa"}, to: "a"},
		{name: "named but failed", sent: []string{entry("c", "up", "ended", "failure")}, args: []string{"--to", "cccccccc"}, code: exitRefused},
		{name: "not there", args: []string{"--to", "eeeeeeee"}, code: exitRefused},
		{name: "older than the list", args: []string{"--to", strings.Repeat("e", 32)}, to: "e"},
		{name: "too short", args: []string{"--to", "a"}, code: exitUse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Value
			sent.Store("")
			b := serve(t, map[string]http.HandlerFunc{
				"GET /api/stacks/local/app/requests": says(200, "["+strings.Join(tc.sent, ",")+"]"),
				"POST /api/stacks/local/app/goback": func(w http.ResponseWriter, r *http.Request) {
					data, _ := io.ReadAll(r.Body)
					sent.Store(string(data))
					says(200, "[brine] request "+planID+"\n\n[brine:done] goback complete\n")(w, r)
				},
			})
			want := ""
			if tc.to != "" {
				want = `{"request":"` + strings.Repeat(tc.to, 32) + `"}`
			}
			got := b.run(append([]string{"goback", "local/app", "--yes"}, tc.args...)...)
			if got.code != tc.code || sent.Load() != want {
				t.Errorf("sent %s: %+v", sent.Load(), got)
			}
		})
	}
	// Without a terminal nothing is even read.
	b := serve(t, nil)
	for _, args := range [][]string{{"goback", "local/app"}, {"goback", "local/app", "--json"}} {
		if got := b.run(args...); got.code != exitRefused || !strings.Contains(got.out+got.err, "--yes") {
			t.Errorf("%+v", got)
		}
	}
}

// A start or a save whose answer does not say what became of it is unknown, and
// is sent once.
func TestAStartedJobOrBackupIsNeverSentAgain(t *testing.T) {
	const jobRuns = "GET /api/stacks/local/app/jobs/seed/runs"
	for _, tc := range []struct {
		name  string
		args  []string
		post  http.HandlerFunc
		runs  string
		code  int
		says  string
		posts int32
	}{
		{"the host did not say", []string{"job", "run", "local/app", "seed"}, says(502, `{"error":"Whether the job started is unknown.","code":"host_no_answer"}`), "", exitUnknown, "brinectl jobs local/app", 1},
		{"cut off", []string{"job", "run", "local/app", "seed"}, cut, "", exitUnknown, "not sent again", 1},
		{"refused", []string{"job", "run", "local/app", "seed"}, says(409, `{"error":"job was refused (job_running)."}`), "", exitRefused, "job_running", 1},
		{"stopped", []string{"job", "run", "local/app", "seed", "--wait"}, says(200, `{"run":"r1","state":"stopped"}`), "", exitFailed, "job seed failed (stopped)", 1},
		{"not read at once", []string{"job", "run", "local/app", "seed", "--wait"}, says(200, `{"run":"r1","state":"unknown"}`), `[{"id":"r1","state":"succeeded"}]`, exitDone, "job seed succeeded", 1},
		{"a save cut off", []string{"backup", "local/app"}, cut, "", exitUnknown, "unknown", 1},
		{"a save not known to have started", []string{"backup", "local/app"}, says(502, `{"error":"Whether it was started is not known."}`), "", exitUnknown, "unknown", 1},
		{"a save with no name", []string{"backup", "local/app"}, says(202, `{}`), "", exitUnknown, "did not say what was started", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int32
			post := func(w http.ResponseWriter, r *http.Request) { posts.Add(1); tc.post(w, r) }
			routes := map[string]http.HandlerFunc{
				"POST /api/stacks/local/app/jobs/seed/run": post,
				"GET /api/stacks/local/app/backup":         says(200, `{"backup_job":""}`),
				"POST /api/stacks/local/app/backup":        post,
			}
			if tc.runs != "" {
				routes[jobRuns] = says(200, tc.runs)
			}
			got := serve(t, routes).run(tc.args...)
			if got.code != tc.code || !strings.Contains(got.out+got.err, tc.says) || posts.Load() != tc.posts {
				t.Errorf("sent %d: %+v", posts.Load(), got)
			}
		})
	}
}

func TestAttentionsExitCode(t *testing.T) {
	const finding = `{"word":"Unhealthy","about":{"name":"app","stack":"local/app"},"hidden":true}`
	for _, tc := range []struct {
		name, findings, notJudged string
		code                      int
		says                      string
	}{
		{"nothing", "", "", exitDone, "Nothing needs attention."},
		{"hidden is still wrong", finding, "", exitAttention, "Unhealthy (hidden)"},
		{"not to this token", "", `{"source":"alerts","why":"not visible to this token"}`, exitDone, "Not all of Brine is shown"},
		{"a disk not sampled", "", `{"source":"disk","host_name":"nas","why":"not read"}`, exitDone, "Not read: disk on nas"},
		{"containers not read", "", `{"source":"containers","host_name":"nas","why":"not read"}`, exitUnknown, "not everything could be read"},
		{"a failed read", "", `{"source":"job_runs","why":"could not be read"}`, exitUnknown, "not everything could be read"},
	} {
		b := serve(t, map[string]http.HandlerFunc{"GET /api/attention": says(200, `{"findings":[`+tc.findings+`],"others":[],"not_judged":[`+tc.notJudged+`]}`)})
		if got := b.run("attention"); got.code != tc.code || !strings.Contains(got.out, tc.says) {
			t.Errorf("%s: %+v", tc.name, got)
		}
		var doc map[string]any
		if got := b.run("attention", "--json"); got.code != tc.code || json.Unmarshal([]byte(got.out), &doc) != nil {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestUpdatesSaysWhatItDoesNotKnow(t *testing.T) {
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/stacks": says(200, `[{"name":"app","host":"local"},{"name":"gone","host":"local"},{"name":"broken","unreadable":true}]`),
		"GET /api/stacks/local/app/updates": says(200, `{"enabled":true,"known":true,"services":[
			{"service":"web","image":"nginx:1","state":"current","versions":{"newer":[{"tag":"2"}]}},
			{"service":"db","image":"postgres:1","state":"pin_outdated"},
			{"service":"cache","image":"redis:1","state":"cannot_tell","reason":"login_required"}]}`),
		"GET /api/stacks/local/gone/updates": says(500, `{"error":"no"}`),
	})
	got := b.run("updates")
	for _, want := range []string{"web      nginx:1     tag 2", "newer than the pinned digest", "Not known: local/app cache: login required", "Not known: local/gone: no", "Not known: broken: the stack cannot be read"} {
		if got.code != exitFailed || !strings.Contains(got.out, want) {
			t.Errorf("no %q: %+v", want, got)
		}
	}
	if got := b.run("updates", "local/app", "--all"); got.code != exitUse {
		t.Errorf("%+v", got)
	}
}

// An address that is not there says, once, that Brine is another release.
func TestAnotherReleaseIsSaidOnceWhenSomethingIsNotThere(t *testing.T) {
	release := func(v string, h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if v != "" {
				w.Header().Set("Brine-Version", v)
			}
			h(w, r)
		}
	}
	containers := says(200, `[{"name":"a"},{"name":"b"}]`)
	for _, tc := range []struct {
		release string
		want    int
		says    string
	}{{"v9", 1, "is v9"}, {"", 1, "does not say which release"}, {"test", 0, ""}} {
		b := serve(t, map[string]http.HandlerFunc{
			"GET /api/stacks/local/app/containers": containers,
			"/":                                    release(tc.release, http.NotFound),
		})
		got := b.run("logs", "local/app")
		if got.code != exitRefused || strings.Count(got.err, "use the brinectl of Brine's own release") != tc.want || !strings.Contains(got.err, tc.says) {
			t.Errorf("%q: %+v", tc.release, got)
		}
	}
	// What Brine itself does not find is no matter of its release.
	b := serve(t, map[string]http.HandlerFunc{"/": release("v9", says(404, `{"error":"stack not found"}`))})
	if got := b.run("history", "local/app"); got.code != exitRefused || strings.Contains(got.err, "release") {
		t.Errorf("%+v", got)
	}
}

// A reason's code is shown to people with spaces, and kept as it is in --json.
func TestReasonsAreInWordsForPeopleOnly(t *testing.T) {
	const sent = `{"id":"` + planID + `","action":"update","state":"ended","outcome":"failure","reason":"execution_failed"}`
	b := serve(t, map[string]http.HandlerFunc{
		"GET /api/stacks/local/app/requests":   says(200, `[`+sent+`]`),
		"GET /api/stacks/local/app/containers": says(200, `[]`),
		"GET /api/runs/r1": says(200, `{"id":"r1","name":"nightly","action":"update","stacks":[{"stack":"local/app"}],
			"executions":[{"state":"ended","at":"2026-01-02T03:04:05Z","steps":[{"stack":"local/app","state":"skipped","reason":"no_containers"}]}]}`),
	})
	for _, tc := range []struct {
		args        []string
		words, code string
	}{
		{[]string{"history", "local/app"}, "execution failed", "execution_failed"},
		{[]string{"status", "local/app"}, "(execution failed)", "execution_failed"},
		{[]string{"runs", "r1"}, "no containers", "no_containers"},
	} {
		if got := b.run(tc.args...); got.code != 0 || !strings.Contains(got.out, tc.words) || strings.Contains(got.out, tc.code) {
			t.Errorf("%v: %+v", tc.args, got)
		}
		if got := b.run(append(tc.args, "--json")...); got.code != 0 || !strings.Contains(got.out, tc.code) {
			t.Errorf("%v: %+v", tc.args, got)
		}
	}
	// Words stay as they are, names with underscores in them too.
	if got := reasonWords("service my_db ended"); got != "service my_db ended" {
		t.Error(got)
	}
}
