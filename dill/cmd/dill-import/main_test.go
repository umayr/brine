package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImportCommand(t *testing.T) {
	var out, stderr bytes.Buffer
	code := run([]string{"compose", "--schema", "./dill.pkl", "-"}, strings.NewReader("services: {web: {image: nginx}}"), &out, &stderr)
	if code != 0 || !strings.Contains(out.String(), `amends "./dill.pkl"`) || !strings.Contains(out.String(), `image = "nginx"`) || stderr.Len() != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out.String(), stderr.String())
	}
}
func TestImportFailuresProduceNoPartialOutput(t *testing.T) {
	for _, tc := range []struct {
		args  []string
		input string
		code  int
	}{
		{nil, "", 2}, {[]string{"compose"}, "", 2}, {[]string{"compose", "-"}, "services: {web: {image: nginx, build: .}}", 2}, {[]string{"compose", "missing"}, "", 1},
	} {
		var out, stderr bytes.Buffer
		code := run(tc.args, strings.NewReader(tc.input), &out, &stderr)
		if code != tc.code || out.Len() != 0 || stderr.Len() == 0 {
			t.Fatalf("args=%v code=%d out=%q stderr=%q", tc.args, code, out.String(), stderr.String())
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return 0, nil }
func TestImportRejectsShortWrites(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"compose", "-"}, strings.NewReader("services: {web: {image: nginx}}"), shortWriter{}, &stderr); code != 1 || !strings.Contains(stderr.String(), io.ErrShortWrite.Error()) {
		t.Fatalf("code=%d stderr=%s", code, stderr.String())
	}
}

func TestImportPinVolumesFlags(t *testing.T) {
	compose := "services: {web: {image: nginx, volumes: ['data:/d']}}\nvolumes: {data: {}}\n"
	var out, stderr bytes.Buffer
	if code := run([]string{"compose", "--pin-volumes", "--compose-project", "shop", "-"}, strings.NewReader(compose), &out, &stderr); code != 0 ||
		!strings.Contains(out.String(), `engineName = "shop_data"`) || !strings.Contains(out.String(), `ownership = "external"`) || stderr.Len() != 0 {
		t.Fatalf("code=%d out=%q stderr=%q", code, out.String(), stderr.String())
	}
	for _, tc := range []struct{ args []string }{
		{[]string{"compose", "--pin-volumes", "-"}},
		{[]string{"compose", "--compose-project", "Bad Name", "-"}},
	} {
		out.Reset()
		stderr.Reset()
		code := run(tc.args, strings.NewReader(compose), &out, &stderr)
		if code != 2 || out.Len() != 0 || !strings.Contains(stderr.String(), "--compose-project") {
			t.Fatalf("args=%v code=%d out=%q stderr=%q", tc.args, code, out.String(), stderr.String())
		}
	}
}

func TestQuadletFolder(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".config", "containers", "systemd")
	for name, content := range map[string]string{
		"web.container":             "[Container]\nImage=example.org/web:1\nVolume=%h/data:/data\nEnvironmentFile=./web.env\n",
		"web.env":                   "TOKEN=made-up-token\n",
		"web.container.d/more.conf": "[Container]\nExec=never\n",
		"sub/db.container":          "[Container]\nImage=example.org/db:1\n",
	} {
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out, said bytes.Buffer
	if code := run([]string{"quadlet", "--schema", "dill.pkl", "--pin-volumes", dir}, strings.NewReader(""), &out, &said); code != 0 {
		t.Fatalf("exit %d: %s", code, said.String())
	}
	for _, want := range []string{`["db"] {`, `"` + home + `/data"`, `dill.required("TOKEN")`, "drop-in folders are not read"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
	for _, want := range []string{"variables; give them with dill --env-file: TOKEN", "systemctl --user stop", filepath.Join(dir, "sub", "db.container")} {
		if !strings.Contains(said.String(), want) {
			t.Errorf("no %q in\n%s", want, said.String())
		}
	}
	if strings.Contains(out.String()+said.String(), "made-up") || strings.Contains(out.String(), "never") {
		t.Errorf("an env value or a drop-in was used:\n%s%s", out.String(), said.String())
	}
}
