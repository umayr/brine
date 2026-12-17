package agentcmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/dill/internal/secretfiles"
)

const secretSentinel = "SENTINEL-agent-value"

func secretsFixture(t *testing.T, e *secretsEndpoint, grants httpsDeployGrants) (func(token, path, body string) (int, string), string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if e.root, err = secretfiles.NewRoot(base); err != nil {
		t.Fatal(err)
	}
	e.slot = make(chan struct{}, 1)
	none := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("wrong backend") })
	handler := authenticatedHTTPS(none, none, none, nil, "monitor", "deploy", grants, e)
	return func(token, path, body string) (int, string) {
		r := httptest.NewRequest(http.MethodPost, "https://agent"+path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if strings.Contains(w.Body.String(), secretSentinel) || strings.Contains(w.Body.String(), base64.StdEncoding.EncodeToString([]byte(secretSentinel))) {
			t.Error(path, "repeated the value")
		}
		return w.Code, strings.TrimSpace(w.Body.String())
	}, base
}

func writeBody(value string) string {
	return fmt.Sprintf(`{"stack":"app","name":"db","uid":%d,"gid":%d,"mode":"0400","value":%q}`, os.Geteuid(), os.Getegid(), base64.StdEncoding.EncodeToString([]byte(value)))
}

func TestSecretsRoutesAuthority(t *testing.T) {
	e := &secretsEndpoint{}
	do, base := secretsFixture(t, e, httpsDeployGrants{"preview": true})
	for _, path := range []string{secretsWritePath, secretsRemovePath, secretsRequirementsPath, secretsStatusPath} {
		for token, want := range map[string]int{"deploy": 403, "monitor": 403, "other": 401} {
			if code, _ := do(token, path, writeBody(secretSentinel)); code != want {
				t.Fatal(path, token, code)
			}
		}
	}
	do, base = secretsFixture(t, e, httpsDeployGrants{"secrets": true})
	if code, _ := do("monitor", secretsWritePath, writeBody(secretSentinel)); code != 403 {
		t.Fatal("monitor token accepted", code)
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatal("refused request wrote", entries, err)
	}
}

func TestSecretsWriteAndRemove(t *testing.T) {
	do, base := secretsFixture(t, &secretsEndpoint{}, httpsDeployGrants{"secrets": true})
	expect := func(path, body string, code int, reply string) {
		t.Helper()
		if gotCode, got := do("deploy", path, body); gotCode != code || got != reply {
			t.Fatal(path, gotCode, got)
		}
	}
	const remove = `{"stack":"app","name":"db"}`
	expect(secretsWritePath, writeBody(secretSentinel), 200, `{"status":"written"}`)
	file := filepath.Join(base, "app", "db")
	if data, err := os.ReadFile(file); err != nil || string(data) != secretSentinel {
		t.Fatal("not written", err)
	}
	expect(secretsRemovePath, remove, 200, `{"status":"removed"}`)
	expect(secretsRemovePath, remove, 200, `{"status":"absent"}`)

	if err := os.WriteFile(file, []byte("external"), 0o400); err != nil {
		t.Fatal(err)
	}
	expect(secretsWritePath, writeBody(secretSentinel), 409, `{"error":"external"}`)
	expect(secretsRemovePath, remove, 409, `{"error":"external"}`)

	valid := writeBody("v")
	for _, body := range []string{
		writeBody(""),
		writeBody(strings.Repeat("v", secretfiles.MaxSize+1)),
		writeBody(strings.Repeat(secretSentinel, 8000)), // over the body limit
		strings.Replace(valid, `"0400"`, `"0644"`, 1),
		strings.Replace(valid, `"app"`, `"../x"`, 1),
		strings.Replace(valid, `"name":"db",`, ``, 1),
		strings.Replace(valid, `"name":"db",`, `"name":"db","name":"db",`, 1),
		strings.Replace(valid, `}`, `,"extra":1}`, 1),
		strings.Replace(valid, `"value":"`, `"value":"!`, 1),
		valid + valid,
		`null`,
	} {
		expect(secretsWritePath, body, 400, `{"error":"invalid_request"}`)
	}
	if code, reply := do("deploy", secretsWritePath+"?x=1", valid); code != 400 {
		t.Fatal("query accepted", code, reply)
	}
}

func TestSecretsRequirements(t *testing.T) {
	var path string
	var refusal error
	const output = `{"contract":"dill.secrets/1","secrets":[]}` + "\n"
	stageOK := true
	e := &secretsEndpoint{
		stages: stageGate(func(_ context.Context, _, _ string, use func(string) error) error {
			if !stageOK {
				return errors.New("digest mismatch")
			}
			return use("/stage/compose.pkl")
		}),
		requirements: func(_ context.Context, p, stack string) ([]byte, error) {
			path = p + "|" + stack
			return []byte(output), refusal
		},
	}
	do, _ := secretsFixture(t, e, httpsDeployGrants{"secrets": true})
	body := fmt.Sprintf(`{"stack":"app","stageId":%q,"manifestSha256":%q}`, strings.Repeat("1", 32), strings.Repeat("a", 64))
	if code, got := do("deploy", secretsRequirementsPath, body); code != 200 || got != strings.TrimSpace(output) || path != "/stage/compose.pkl|app" {
		t.Fatal(code, got, path)
	}
	for _, tc := range []struct {
		err  error
		code int
		body string
	}{
		{secretfiles.InvalidRequest, 400, `{"error":"invalid_request"}`},
		{secretfiles.Unavailable, 503, `{"error":"unavailable"}`},
		{errors.New("private detail"), 503, `{"error":"unavailable"}`},
	} {
		refusal = tc.err
		if code, got := do("deploy", secretsRequirementsPath, body); code != tc.code || got != tc.body {
			t.Fatal(tc.err, code, got)
		}
	}
	refusal, stageOK, path = nil, false, ""
	if code, got := do("deploy", secretsRequirementsPath, body); code != 503 || path != "" {
		t.Fatal("unverified stage evaluated", code, got, path)
	}
	if code, _ := do("deploy", secretsRequirementsPath, `{"stack":"app"}`); code != 400 {
		t.Fatal(code)
	}
}

// The real CLI output is passed through; anything else is refused.
func TestCLISecretRequirements(t *testing.T) {
	dir := t.TempDir()
	run := func(script string, envs *stackEnvs) ([]byte, error) {
		exe := filepath.Join(dir, "dill")
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return cliSecretReport("requirements", exe, "/pkl", envs)(context.Background(), filepath.Join(dir, "compose.pkl"), "app")
	}
	const good = `{"contract":"dill.secrets/1","secrets":[{"name":"db","uid":0,"gid":0,"mode":"0400"}]}`
	envs := &stackEnvs{digestKey: "k", secretsDir: "/run/dill/secrets"}
	out, err := run(`[ "$*" = "secrets requirements -f `+filepath.Join(dir, "compose.pkl")+` -p app" ] && [ -z "$DILL_AGENT_DIGEST_KEY" ] && echo '`+good+`'`, envs)
	if err != nil || string(out) != good+"\n" {
		t.Fatal(err, string(out))
	}
	if _, err := run(`echo '{"contract":"dill.secrets/1","error":"invalid_request"}'; exit 1`, envs); !errors.Is(err, secretfiles.InvalidRequest) {
		t.Fatal(err)
	}
	for _, script := range []string{`echo nonsense`, `echo '` + good + `'; exit 1`, `echo '{"contract":"other","secrets":[]}'`, `echo '` + good + good + `'`} {
		if _, err := run(script, nil); !errors.Is(err, secretfiles.Unavailable) {
			t.Fatal(script, err)
		}
	}
}

// Every subprocess that evaluates a stack finds the same secret files.
func TestAgentChildrenGetSecretsDir(t *testing.T) {
	env, err := (&stackEnvs{secretsDir: "/srv/secrets"}).child("app", []string{"DILL_PKL_PATH=/pkl"})
	if err != nil || !slices.Contains(env, "DILL_SECRETS_DIR=/srv/secrets") {
		t.Fatal(env, err)
	}
}

// The grant without preview and staging must answer, not reach a nil handler.
func TestSecretsRoutesWithoutBackend(t *testing.T) {
	handler := authenticatedHTTPS(nil, nil, nil, nil, "monitor", "deploy", httpsDeployGrants{"secrets": true})
	for _, path := range []string{secretsWritePath, secretsRemovePath, secretsRequirementsPath, secretsStatusPath} {
		for token, want := range map[string]int{"deploy": 503, "monitor": 404} {
			r := httptest.NewRequest(http.MethodPost, "https://agent"+path, strings.NewReader(writeBody("v")))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != want || want == 503 && strings.TrimSpace(w.Body.String()) != `{"error":"unavailable"}` {
				t.Fatal(path, token, w.Code, w.Body.String())
			}
		}
	}
}

func TestSecretsGrantNeedsADeployingGrant(t *testing.T) {
	start := func(grants ...string) string {
		args := []string{"--https-listen", "127.0.0.1:8443", "--https-staging-root", "/staging", "--https-staging-catalog", "/catalog", "--https-deploy-grant", "secrets"}
		for _, g := range grants {
			args = append(args, "--https-deploy-grant", g)
		}
		var diagnostics bytes.Buffer
		if Main(args, io.Discard, &diagnostics, true) == 0 {
			t.Fatal("incomplete configuration started")
		}
		return diagnostics.String()
	}
	const rule = "secrets grant requires apply"
	for _, grants := range [][]string{nil, {"preview"}, {"preview", "remove", "start", "restart", "candidate-prepare"}} {
		if got := start(grants...); !strings.Contains(got, rule) {
			t.Fatal(grants, got)
		}
	}
	for _, deploying := range []string{"apply", "journal-apply", "checked-apply", "candidate-apply"} {
		if got := start(deploying); strings.Contains(got, rule) {
			t.Fatal(deploying, got)
		}
	}
}

func TestSecretsStatusRoute(t *testing.T) {
	calls := ""
	report := func(name string) secretsReport {
		return func(_ context.Context, p, stack string) ([]byte, error) {
			calls += name + " " + p + " " + stack
			return []byte(`{"contract":"dill.secrets/1","secrets":[]}`), nil
		}
	}
	e := &secretsEndpoint{
		stages:       stageGate(func(_ context.Context, _, _ string, use func(string) error) error { return use("/stage/compose.pkl") }),
		requirements: report("requirements"),
		status:       report("status"),
	}
	do, _ := secretsFixture(t, e, httpsDeployGrants{"secrets": true})
	body := fmt.Sprintf(`{"stack":"app","stageId":%q,"manifestSha256":%q}`, strings.Repeat("1", 32), strings.Repeat("a", 64))
	if code, _ := do("deploy", secretsStatusPath, body); code != 200 || calls != "status /stage/compose.pkl app" {
		t.Fatal(code, calls)
	}
	if code, got := do("deploy", secretsStatusPath, `{"stack":"app"}`); code != 400 || got != `{"error":"invalid_request"}` {
		t.Fatal(code, got)
	}
}

func TestCLISecretStatusDropsPaths(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "dill")
	run := func(script string) (string, error) {
		if err := os.WriteFile(exe, []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
		out, err := cliSecretReport("status", exe, "/pkl", &stackEnvs{secretsDir: "/srv/secrets"})(context.Background(), filepath.Join(dir, "compose.pkl"), "app")
		return strings.TrimSpace(string(out)), err
	}
	got, err := run(`[ "$2" = status ] && [ "$DILL_SECRETS_DIR" = /srv/secrets ] || exit 9
echo '{"contract":"dill.secrets/1","secrets":[{"name":"db","uid":0,"gid":0,"mode":"0400","path":"/srv/secrets/app/db","managed":false,"status":"missing"}]}'
`)
	if want := `{"contract":"dill.secrets/1","secrets":[{"name":"db","uid":0,"gid":0,"mode":"0400","managed":false,"status":"missing"}]}`; err != nil || got != want {
		t.Fatal(got, err)
	}
	if got, err := run(`echo '{"contract":"dill.secrets/1","secrets":[{"name":"db","value":"x"}]}'
`); got != "" || !errors.Is(err, secretfiles.Unavailable) {
		t.Fatal("unknown field passed on", got, err)
	}
}
