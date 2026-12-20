package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/secrets"
)

// dataDirText returns every file under dir, and the history of every Git
// repository in it, as one string.
func dataDirText(t *testing.T, dir string) string {
	t.Helper()
	var out strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // a socket or a file that vanished says nothing
		}
		if d.IsDir() {
			if _, err := os.Stat(filepath.Join(path, ".git")); err == nil {
				log, _ := exec.Command("git", "-C", path, "log", "--all", "-p", "--format=%B%an%ae").CombinedOutput()
				out.Write(log)
			}
			return nil
		}
		if d.Type().IsRegular() {
			b, _ := os.ReadFile(path)
			out.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// findEncoded names the first form in which value appears in text: as it is, in
// hex, or in standard or URL base64, with or without padding. A value inside a
// larger run of bytes encodes differently depending on where it starts, so base64
// is also checked at each of the three offsets, leaving out the few characters
// at either end that the neighbouring bytes change.
func findEncoded(text, value string) string {
	if strings.Contains(text, value) {
		return "raw text"
	}
	hexed := hex.EncodeToString([]byte(value))
	if strings.Contains(text, hexed) || strings.Contains(text, strings.ToUpper(hexed)) {
		return "hex"
	}
	for name, enc := range map[string]*base64.Encoding{"standard base64": base64.RawStdEncoding, "URL base64": base64.RawURLEncoding} {
		for offset := 0; offset < 3; offset++ {
			encoded := enc.EncodeToString(append(make([]byte, offset), value...))
			lead := [3]int{0, 2, 3}[offset]
			if len(encoded) <= lead+3 {
				continue
			}
			if strings.Contains(text, encoded[lead:len(encoded)-3]) {
				return name + " at offset " + string(rune('0'+offset))
			}
		}
	}
	return ""
}

func TestFindEncodedSeesEveryForm(t *testing.T) {
	for name, text := range map[string]string{
		"raw":      "a " + sentinel + " b",
		"hex":      hex.EncodeToString([]byte(sentinel)),
		"std":      base64.StdEncoding.EncodeToString([]byte(sentinel)),
		"url":      base64.URLEncoding.EncodeToString([]byte(sentinel)),
		"offset 1": base64.StdEncoding.EncodeToString([]byte("x" + sentinel + "yz")),
		"offset 2": base64.URLEncoding.EncodeToString([]byte("xy" + sentinel + "z")),
	} {
		if findEncoded(text, sentinel) == "" {
			t.Errorf("%s: not found", name)
		}
	}
	if findEncoded("nothing here, "+base64.StdEncoding.EncodeToString([]byte("another value")), sentinel) != "" {
		t.Error("found in unrelated text")
	}
}

// A value Brine acquires for a binding goes to the host that needs it and
// nowhere else: not a page, an API answer, a streamed lifecycle answer, the
// history, a source revision, a Git commit, the audit log, a log line or the
// request that asks the host to plan and apply.
func TestPlantedSecretValueReachesOnlyTheHost(t *testing.T) {
	f := secretsServer(t)
	logs := captureLog(t)
	cookie, csrf := secretsLogin(t, f.s)
	if code := request(f.s, http.MethodPost, "/stacks/example/managed-secrets", fmt.Sprintf("_csrf=%s&revision=0&action=save&name=db-password&connection=vault&vaultPath=app/db&property=password", csrf), map[string]string{"Cookie": cookie, "Content-Type": "application/x-www-form-urlencoded"}).Code; code != http.StatusSeeOther {
		t.Fatalf("bind: %d", code)
	}

	var seen bytes.Buffer
	for _, verb := range []string{"plan", "up", "start", "restart", "stop", "down"} {
		code, body := operate(t, f.s, verb)
		if code != http.StatusOK {
			t.Fatalf("api %s: %d %s", verb, code, body)
		}
		seen.WriteString(body) // streamed answers included
	}
	for _, action := range []string{"plan", "deploy", "start", "restart"} {
		result := f.webhook(t, action, "req_planted_"+action)
		if result.Status != "completed" {
			t.Fatalf("webhook %s: %+v", action, result)
		}
		fmt.Fprintf(&seen, "%+v", result)
	}
	f.s.rewriteSecrets(context.Background())

	pages := []string{
		"/stacks/example", "/web/stacks/example/managed-secrets", "/web/stacks/example/history",
		"/activity", "/settings", "/settings/secrets", "/settings/audit", "/settings/audit/export", "/settings/source-history",
	}
	for _, path := range pages {
		w := request(f.s, http.MethodGet, path, "", map[string]string{"Cookie": cookie})
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d", path, w.Code)
		}
		seen.WriteString(w.Body.String())
	}
	for _, path := range []string{"/api/stacks", "/api/stacks/example", "/api/stacks/example/files", "/api/stacks/example/git", "/api/stacks/example/validate"} {
		seen.WriteString(request(f.s, http.MethodGet, path, "", bearer).Body.String())
	}
	f.host.mu.Lock()
	last := f.host.syntheticHost.last
	f.host.mu.Unlock()
	if last == nil {
		t.Fatal("nothing reached the host")
	}
	seen.WriteString(fmt.Sprint(last))
	seen.WriteString(logs.String())
	seen.WriteString(auditFile(t, f.s))
	seen.WriteString(dataDirText(t, f.s.cfg.DataDir))

	if form := findEncoded(seen.String(), sentinel); form != "" {
		t.Fatalf("the planted value reached something other than the host, as %s", form)
	}
	// The host did receive it, which is what the binding is for.
	if len(f.host.values) == 0 || f.host.values[0] != sentinel {
		t.Fatalf("the host was sent %q", f.host.values)
	}
}

// Another stack's bindings are neither shown nor used: a stack's page, panel
// and API answer carry only its own, and its operations write only its own.
func TestStacksDoNotSeeEachOthersBindings(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	if _, err := f.st.Create("other", "config { engine = \"docker\" }\n"); err != nil {
		t.Fatal(err)
	}
	cookie, csrf := secretsLogin(t, f.s)
	headers := map[string]string{"Cookie": cookie}

	if snapshot, err := f.s.secrets.Store.Load("other"); err != nil || len(snapshot.Bindings) != 0 {
		t.Fatalf("other stack holds bindings: %+v %v", snapshot, err)
	}
	own := request(f.s, http.MethodGet, "/web/stacks/example/managed-secrets", "", headers).Body.String()
	if !strings.Contains(own, "Vault · app/db / password") {
		t.Fatalf("own panel does not show the binding:\n%s", own)
	}
	for _, path := range []string{"/web/stacks/other/managed-secrets", "/stacks/other", "/web/stacks/other/history"} {
		if body := request(f.s, http.MethodGet, path, "", headers).Body.String(); strings.Contains(body, "app/db") || strings.Contains(body, "Managed by Brine") {
			t.Fatalf("%s shows another stack's binding", path)
		}
	}
	for _, path := range []string{"/api/stacks/other", "/api/stacks/other/files"} {
		if body := request(f.s, http.MethodGet, path, "", bearer).Body.String(); strings.Contains(body, "app/db") {
			t.Fatalf("%s shows another stack's binding", path)
		}
	}
	// The retired API cannot be read for either stack.
	for _, name := range []string{"example", "other"} {
		if w := request(f.s, http.MethodGet, "/api/stacks/"+name+"/secret-bindings", "", bearer); w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "app/db") {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	// A deploy of the bound stack writes its files under its own name.
	if result := f.webhook(t, "deploy", "req_isolation"); result.Status != "completed" {
		t.Fatalf("%+v", result)
	}
	// A stack with no bindings of its own gets none written, whatever it runs.
	for _, verb := range []string{"plan", "up", "start", "restart"} {
		if code, body := operateOn(t, f.s, "other", verb); code != http.StatusOK {
			t.Fatalf("other %s: %d %s", verb, code, body)
		}
	}
	got := f.host.writtenStacks()
	if len(got) == 0 {
		t.Fatal("the bound stack had no file written")
	}
	for _, stack := range got {
		if stack != "example" {
			t.Fatalf("files were written for %q", got)
		}
	}
	if calls := f.log(t); strings.Contains(calls, "secrets remove") || strings.Count(calls, "secrets write") != strings.Count(calls, "secrets write db-password") {
		t.Fatal("another stack's operations touched secret files")
	}
	// A binding is saved only for the stack whose route it is posted to.
	form := fmt.Sprintf("_csrf=%s&revision=0&action=save&name=api-token&connection=vault&vaultPath=other/path&property=token", csrf)
	if code := request(f.s, http.MethodPost, "/stacks/other/managed-secrets", form, map[string]string{"Cookie": cookie, "Content-Type": "application/x-www-form-urlencoded"}).Code; code != http.StatusSeeOther {
		t.Fatalf("bind other: %d", code)
	}
	if snapshot, _ := f.s.secrets.Store.Load("example"); len(snapshot.Bindings) != 1 || snapshot.Bindings["api-token"].Path != "" {
		t.Fatalf("example's bindings changed: %+v", snapshot.Bindings)
	}
}

// A binding Brine cannot resolve shows when the stack is planned, before the
// host is asked anything, and names the secret but not a value.
func TestPlanNamesABindingItCannotResolve(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	f.bind(t)
	f.providers.err = secrets.ErrNotFound
	code, body := operate(t, f.s, "plan")
	if code == http.StatusOK || !strings.Contains(body, "db-password (secret not found)") || strings.Contains(body, sentinel) {
		t.Fatalf("%d %s", code, body)
	}
	for _, call := range strings.Split(f.log(t), "\n") {
		if strings.HasPrefix(call, "plan ") || strings.HasPrefix(call, "apply ") || strings.Contains(call, "secrets write") {
			t.Fatalf("host was asked: %s", call)
		}
	}
}

// A file that already exists on the host needs no binding: an unbound name is
// external, Brine writes nothing for it and the panel says so, and the stack
// plans and deploys against the file as it is.
func TestExistingHostFileNeedsNoBinding(t *testing.T) {
	f := secretsServer(t)
	captureLog(t)
	cookie, _ := secretsLogin(t, f.s)
	panel := request(f.s, http.MethodGet, "/web/stacks/example/managed-secrets", "", map[string]string{"Cookie": cookie}).Body.String()
	for _, want := range []string{"db-password", "External", "Brine does not write this file.", "<code>present</code>"} {
		if !strings.Contains(panel, want) {
			t.Fatalf("panel missing %q:\n%s", want, panel)
		}
	}
	for _, verb := range []string{"plan", "up"} {
		if code, body := operate(t, f.s, verb); code != http.StatusOK {
			t.Fatalf("%s: %d %s", verb, code, body)
		}
	}
	if calls := f.log(t); strings.Contains(calls, "secrets write") || strings.Contains(calls, "secrets remove") || !strings.Contains(calls, "apply up") {
		t.Fatalf("unexpected calls:\n%s", calls)
	}
}

func (h *secretHost) writtenStacks() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.stacks...)
}
