package recipes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The Redis start script runs here as in the container, under dash where there
// is one, with a stand-in for the image's entrypoint that reports what it got.
func TestRedisStartScript(t *testing.T) {
	pklBin := pklPath(t)
	shell, err := exec.LookPath("dash")
	if err != nil {
		shell = "/bin/sh"
	}
	r, _ := Get("redis")
	files, _, problems := r.Build("cache", "docker", func(name string) string {
		for _, f := range r.Fields {
			if f.Name == name {
				return f.Value()
			}
		}
		return ""
	})
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	var got struct {
		Config struct {
			Services map[string]struct{ Command []string }
		}
	}
	eval(t, pklBin, filepath.Join(project(t, files), MainFile), &got)
	command := got.Config.Services["redis"].Command
	if len(command) != 3 || command[0] != "sh" {
		t.Fatalf("command %q", command)
	}

	bin := t.TempDir()
	stub := "#!/bin/sh\necho \"args: $*\"\ncat\n"
	if err := os.WriteFile(filepath.Join(bin, "docker-entrypoint.sh"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	start := func(secret *string) (string, error) {
		file := filepath.Join(t.TempDir(), "password")
		if secret != nil {
			if err := os.WriteFile(file, []byte(*secret), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		script := strings.ReplaceAll(command[2], "/run/secrets/password", file)
		cmd := exec.Command(shell, "-c", script)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
		out, err := cmd.Output()
		return string(out), err
	}

	const args = "args: redis-server - --appendonly yes\n"
	for _, password := range []string{
		"plain", " spaces around ", `"double" and 'single'`, `back\slash\n \" \\`, `$HOME $(id) ` + "`id`", "# not a comment", "tab\there", "unicode é", "EOF",
	} {
		// A trailing newline, as an editor leaves, is not part of the password.
		for _, secret := range []string{password, password + "\n"} {
			out, err := start(&secret)
			if want := args + `requirepass "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(password) + "\"\n"; err != nil || out != want {
				t.Errorf("%q: %v\n got %q\nwant %q", secret, err, out, want)
			}
		}
	}
	for name, secret := range map[string]string{"empty": "", "only a newline": "\n", "two lines": "one\ntwo", "carriage return": "one\r\n"} {
		if out, err := start(&secret); err == nil || out != "" {
			t.Errorf("%s started: %v %q", name, err, out)
		}
	}
	if out, err := start(nil); err == nil || out != "" {
		t.Errorf("a missing file started: %v %q", err, out)
	}
}
