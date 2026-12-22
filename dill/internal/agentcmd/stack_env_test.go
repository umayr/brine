package agentcmd

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/brokersecret"
	"github.com/umayr/brine/dill/internal/digestkey"
	"github.com/umayr/brine/dill/internal/operation"
)

const fakeValue = "fake-env-value-1"

func writeEnvFile(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStackEnvFlags(t *testing.T) {
	var e stackEnvs
	for _, bad := range []string{"", "rel/path", "/a/../b", "/a/", "//a"} {
		if (&stackEnvs{}).setDefault(bad) == nil {
			t.Errorf("default accepted %q", bad)
		}
	}
	if e.setDefault("/etc/dill/all.env") != nil || e.setDefault("/etc/dill/other.env") == nil {
		t.Fatal("default must be accepted once")
	}
	for _, bad := range []string{"web", "=/x", "web=", "web=rel", "web=/a/../b", "Bad Name=/x", "web=/x/"} {
		if (&stackEnvs{}).addStack(bad) == nil {
			t.Errorf("stack flag accepted %q", bad)
		}
	}
	if e.addStack("web=/etc/dill/web.env") != nil || e.addStack("web=/etc/dill/web2.env") == nil || e.addStack("api=/etc/dill/api.env") != nil {
		t.Fatal("stack flag duplicate handling")
	}
	if e.path("web") != "/etc/dill/web.env" || e.path("other") != "/etc/dill/all.env" {
		t.Fatal("per-stack file must replace the default; default applies elsewhere")
	}
	var none *stackEnvs
	if none.path("web") != "" || none.configured() {
		t.Fatal("nil envs configures nothing")
	}
}

func TestStackEnvFileRefusals(t *testing.T) {
	dir := t.TempDir()
	dir, _ = filepath.EvalSymlinks(dir)
	good := writeEnvFile(t, dir, "good.env", "A="+fakeValue+"\n", 0600)
	if _, err := readEnvFile(good); err != nil {
		t.Fatal(err)
	}
	loose := writeEnvFile(t, dir, "loose.env", "A=1\n", 0640)
	link := filepath.Join(dir, "link.env")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	big := writeEnvFile(t, dir, "big.env", "A="+strings.Repeat("x", envValueLimit+1)+"\n", 0600)
	huge := writeEnvFile(t, dir, "huge.env", strings.Repeat("# "+strings.Repeat("c", 1000)+"\n", 1100), 0600)
	for name, p := range map[string]string{"group-readable": loose, "symlink": link, "missing": filepath.Join(dir, "none.env"), "directory": dir,
		"relative": "good.env", "unclean": dir + "/./good.env", "long value": big, "oversized file": huge} {
		if _, err := readEnvFile(p); err == nil {
			t.Errorf("%s accepted", name)
		} else if err.Error() != errEnvFile.Error() || strings.Contains(err.Error(), dir) {
			t.Errorf("%s error leaks detail: %v", name, err)
		}
	}
}

func TestStackEnvReservedAndInvalidKeys(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	for _, key := range []string{"DILL_ANYTHING", "DILL_PKL_PATH", "DILL_SECRET_POLICY", "PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE", "XDG_CONFIG_HOME", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PKL_EXEC", "PKL_ANYTHING"} {
		p := writeEnvFile(t, dir, "r.env", "SAFE=1\n"+key+"="+fakeValue+"\n", 0600)
		_, err := readEnvFile(p)
		if err == nil || strings.Contains(err.Error(), fakeValue) || strings.Contains(err.Error(), dir) {
			t.Errorf("%s: %v", key, err)
		}
		e := &stackEnvs{def: p}
		got := e.check()
		if key != "DILL_PKL_PATH" && key != "DILL_SECRET_POLICY" && (got == nil || !strings.Contains(got.Error(), key) || strings.Contains(got.Error(), fakeValue)) {
			t.Errorf("startup error must name key %s without value: %v", key, got)
		}
		if _, err := e.child("web", nil); err == nil || err.Error() != errEnvFile.Error() {
			t.Errorf("%s: operation error not fixed: %v", key, err)
		}
	}
	for _, key := range []string{"1BAD", "A-B", "A B", "A.B"} {
		p := writeEnvFile(t, dir, "k.env", key+"="+fakeValue+"\n", 0600)
		if _, err := readEnvFile(p); err == nil {
			t.Errorf("accepted key %q", key)
		}
	}
	// Names merely resembling reserved ones are fine.
	p := writeEnvFile(t, dir, "ok.env", "DILLY=1\nPATHS=2\nMY_LANG=3\nPKLX=4\n", 0600)
	if _, err := readEnvFile(p); err != nil {
		t.Fatal(err)
	}
}

// capture runs a fake child that records its entire environment.
func fakeChild(t *testing.T, dir string) (exe, capture string) {
	exe, capture = filepath.Join(dir, "child"), filepath.Join(dir, "captured")
	script := "#!/bin/sh\nenv > '" + capture + "'\nexit 1\n"
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return
}

func captured(t *testing.T, capture string) map[string]string {
	raw, err := os.ReadFile(capture)
	if err != nil {
		return nil
	}
	_ = os.Remove(capture)
	out := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		k, v, _ := strings.Cut(l, "=")
		out[k] = v
	}
	for _, shell := range []string{"PWD", "OLDPWD", "SHLVL", "_"} { // added by /bin/sh itself
		delete(out, shell)
	}
	return out
}

func TestStackEnvDeliveredOnEveryPath(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	exe, capture := fakeChild(t, dir)
	def := writeEnvFile(t, dir, "default.env", "SHARED=default-value\nONLY_DEFAULT=1\n", 0600)
	web := writeEnvFile(t, dir, "web.env", "TOKEN='"+fakeValue+"'\n", 0600)
	envs := &stackEnvs{def: def, stacks: map[string]string{"web": web}, digestKey: strings.Repeat("ab", digestkey.Size)}
	entry, pkl, socket := filepath.Join(dir, "compose.pkl"), "/trusted/pkl", "unix:///run/example.sock"
	ctx := context.Background()
	expected := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "web_web", ID: strings.Repeat("c", 64)}, {Kind: "network", Name: "web", ID: strings.Repeat("d", 64)}}}
	paths := map[string]func(stack string){
		"preview": func(s string) { _, _ = cliPreview(exe, pkl, socket, "daemon", "/state", envs)(ctx, entry, s) },
		"down": func(s string) {
			_, _ = cliPreviewFor("down", exe, pkl, socket, "daemon", "/state", envs)(ctx, entry, s)
		},
		"lifecycle": func(s string) {
			_, _ = cliPreviewFor("stop", exe, pkl, socket, "daemon", "/state", envs)(ctx, entry, s)
		},
		"apply": func(s string) {
			cliApply(exe, pkl, socket, "daemon", "/state", envs)(ctx, entry, s, operation.Digest("selection"), strings.Repeat("e", 32), operation.Digest("q"), expected)
		},
		"lifecycle apply": func(s string) {
			cliApplyFor("stop", exe, pkl, socket, "daemon", "/state", envs)(ctx, entry, s, operation.Digest("selection"), strings.Repeat("e", 32), operation.Digest("q"), expected)
		},
		"prepared capture": func(s string) {
			_, _ = cliPreparedCapture(exe, pkl, socket, "qualified-test-daemon", dir, envs)(ctxWithDeadline(t), entry, s, expected)
		},
		"broker requirements": func(s string) { _, _ = brokerCLI{exe: exe, pkl: pkl, envs: envs}.requirements(ctx, entry, s) },
		"broker call": func(s string) {
			_, _ = brokerCLI{exe: exe, pkl: pkl, envs: envs}.call(ctx, "broker-preflight", entry, brokersecret.Scope{Stack: s}, nil)
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			run("web")
			env := captured(t, capture)
			if env["TOKEN"] != fakeValue || env["DILL_PKL_PATH"] != pkl {
				t.Fatalf("stack file not delivered with agent entries intact: %v", env)
			}
			if env[digestkey.Env] != envs.digestKey {
				t.Fatal("child did not receive the agent digest key")
			}
			if _, leaked := env["SHARED"]; leaked {
				t.Fatal("per-stack file must replace, not merge with, the default")
			}
			run("other")
			env = captured(t, capture)
			if env["SHARED"] != "default-value" || env["ONLY_DEFAULT"] != "1" || env["TOKEN"] != "" {
				t.Fatalf("default file not used for a stack without its own: %v", env)
			}
		})
	}
}

func ctxWithDeadline(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5e9)
	t.Cleanup(cancel)
	return ctx
}

func TestStackWithoutEnvFileUnchanged(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	exe, capture := fakeChild(t, dir)
	t.Setenv("AMBIENT_SENTINEL", "ambient")
	for _, envs := range []*stackEnvs{nil, {}, {stacks: map[string]string{"web": "/unused"}}} {
		_, _ = cliPreview(exe, "/trusted/pkl", "unix:///run/example.sock", "daemon", "/state", envs)(context.Background(), filepath.Join(dir, "compose.pkl"), "api")
		env := captured(t, capture)
		if len(env) != 2 || env["DILL_PKL_PATH"] != "/trusted/pkl" || env["DILL_PKL_ROOT_DIR"] != dir {
			t.Fatalf("child environment changed for a stack without a file: %v", env)
		}
	}
}

func TestStackEnvReadFreshAndFailuresBeforeChild(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	exe, capture := fakeChild(t, dir)
	p := writeEnvFile(t, dir, "web.env", "TOKEN=first\n", 0600)
	envs := &stackEnvs{stacks: map[string]string{"web": p}}
	run := func() error {
		_, err := cliPreview(exe, "/trusted/pkl", "unix:///run/example.sock", "daemon", "/state", envs)(context.Background(), filepath.Join(dir, "compose.pkl"), "web")
		return err
	}
	_ = run()
	if captured(t, capture)["TOKEN"] != "first" {
		t.Fatal("first value missing")
	}
	writeEnvFile(t, dir, "web.env", "TOKEN=second\n", 0600)
	_ = run()
	if captured(t, capture)["TOKEN"] != "second" {
		t.Fatal("file must be read again for each operation")
	}
	// Broken file: no child runs, fixed errors, no path or value.
	writeEnvFile(t, dir, "web.env", "TOKEN="+fakeValue+"\nPATH=/evil\n", 0600)
	if err := run(); err == nil || err.Error() != errEnvFile.Error() {
		t.Fatalf("preview: %v", err)
	}
	if captured(t, capture) != nil {
		t.Fatal("child ran with an unusable env file")
	}
	status, owned := cliApply(exe, "/trusted/pkl", "unix:///run/example.sock", "daemon", "/state", envs)(context.Background(), filepath.Join(dir, "compose.pkl"), "web", operation.Digest("s"), strings.Repeat("e", 32), operation.Digest("q"),
		operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "web_web", ID: strings.Repeat("c", 64)}, {Kind: "network", Name: "web", ID: strings.Repeat("d", 64)}}})
	if owned != nil || status.State != "failed" || status.Effects != "none" || len(status.Errors) != 1 || status.Errors[0].Code != "ENV_FILE_UNAVAILABLE" || !validDeploymentStatus(status) {
		t.Fatalf("apply status: %+v", status)
	}
	if captured(t, capture) != nil {
		t.Fatal("apply child ran with an unusable env file")
	}
	for _, s := range []string{status.Errors[0].Message, status.Errors[0].Code} {
		if strings.Contains(s, dir) || strings.Contains(s, fakeValue) || strings.Contains(s, "PATH") {
			t.Fatalf("leak: %q", s)
		}
	}
}

func TestAgentRefusesBadEnvFlags(t *testing.T) {
	base := []string{"--https-listen", "127.0.0.1:1"}
	for _, args := range [][]string{
		{"--https-env-file", "relative.env"},
		{"--https-env-file", "/a/b.env", "--https-env-file", "/a/c.env"},
		{"--https-stack-env-file", "web"},
		{"--https-stack-env-file", "web=/a/b.env", "--https-stack-env-file", "web=/a/c.env"},
		{"--https-stack-env-file", "Bad Stack=/a/b.env"},
		{"--https-stack-env-file", "web=../b.env"},
		// well-formed but no deployment preview to use it
		{"--https-env-file", "/a/b.env"},
	} {
		if err := serveAgent(append(append([]string{}, base...), args...), nil, new(strings.Builder), true); err == nil {
			t.Errorf("agent started with %v", args)
		}
	}
}

func TestStackEnvRepeatedKeyKeepsFirstValue(t *testing.T) {
	p := writeEnvFile(t, t.TempDir(), "dup.env", "APP_TOKEN=first\nAPP_TOKEN=second\n", 0o600)
	e := &stackEnvs{def: p}
	env, err := e.child("web", []string{"DILL_PKL_PATH=/pkl"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(env, "\n") != "APP_TOKEN=first\nDILL_PKL_PATH=/pkl" {
		t.Fatalf("repeated key must keep its first value, as --env-file does: %q", env)
	}
}
