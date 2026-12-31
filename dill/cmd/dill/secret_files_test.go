package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

const secretFileSentinel = "SENTINEL-secret-files-cli"

func runSecretFilesTest(t *testing.T, stdin string, args ...string) (string, int) {
	t.Helper()
	var out bytes.Buffer
	err := runSecretFiles(context.Background(), commandOptions{}, args, strings.NewReader(stdin), &out)
	printed := out.String()
	if err != nil {
		printed += err.Error()
	}
	if strings.Contains(printed, secretFileSentinel) {
		t.Fatalf("%v printed a value", args[:1])
	}
	return out.String(), exitCodeFor(err)
}

func TestSecretFilesCLI(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	if err := os.Chown(base, uid, gid); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "secrets")
	cfg := &config.DillConfig{Name: "app", Secrets: []config.SecretRequirement{{Name: "db"}}, Services: map[string]*config.Service{
		"web": {Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", UID: int64(uid), GID: int64(gid), Mode: 0400}}},
	}}
	old := configLoader
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) { return cfg, nil }
	defer func() { configLoader = old }()

	owner := `"uid":` + strconv.Itoa(uid) + `,"gid":` + strconv.Itoa(gid)
	entry := `{"name":"db",` + owner + `,"mode":"0400"`
	state := entry + `,"path":"` + filepath.Join(root, "app", "db") + `",`
	write := []string{"write", "-p", "app", "--name", "db", "--uid", strconv.Itoa(uid), "--gid", strconv.Itoa(gid), "--mode", "0400", "--secrets-dir", root}
	remove := []string{"remove", "-p", "app", "--name", "db", "--secrets-dir", root}
	status := []string{"status", "-f", "compose.pkl", "-p", "app", "--secrets-dir", root}
	ok := func(body string) string { return `{"contract":"dill.secrets/1",` + body + "}\n" }

	for _, step := range []struct {
		stdin string
		args  []string
		want  string
		code  int
	}{
		{"", []string{"requirements", "-f", "compose.pkl", "-p", "app"}, ok(`"secrets":[` + entry + `}]`), 0},
		{"", status, ok(`"secrets":[` + state + `"managed":false,"status":"missing"}]`), 0},
		{secretFileSentinel, write, ok(`"status":"written"`), 0},
		{"", status, ok(`"secrets":[` + state + `"managed":true,"status":"present"}]`), 0},
		{"", remove, ok(`"status":"removed"`), 0},
		{"", remove, ok(`"status":"absent"`), 0},
		{"", write, ok(`"error":"invalid_request"`), 1},
		{secretFileSentinel + strings.Repeat("x", 65536), write, ok(`"error":"invalid_request"`), 1},
		{secretFileSentinel, []string{"write", "-p", "app", "--name", "db", "--uid", "0", "--gid", "0", "--mode", "0644", "--secrets-dir", root}, ok(`"error":"invalid_request"`), 1},
		{"", []string{"requirements", "-f", "compose.pkl", "-p", "other"}, ok(`"error":"invalid_request"`), 1},
		{"", []string{"remove", "-p", "app", "--name", "db", "--secrets-dir", "relative"}, ok(`"error":"invalid_request"`), 1},
		{"", []string{secretFileSentinel}, "", 2},
		{secretFileSentinel, []string{"write", "-p", "app", "--name", "db", "--mode", "0400", "--secrets-dir", root}, "", 2},
		{"", append(write, secretFileSentinel), "", 2},
		{"", []string{"write", "--value", secretFileSentinel}, "", 2},
	} {
		out, code := runSecretFilesTest(t, step.stdin, step.args...)
		if out != step.want || code != step.code {
			t.Fatalf("%v: exit %d, %q; want exit %d, %q", step.args[0], code, out, step.code, step.want)
		}
	}

	// The stack's folder went with its last file; whoever puts one there makes it.
	if err := os.Mkdir(filepath.Join(root, "app"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "app", "db"), []byte(secretFileSentinel), 0400); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{write, remove} {
		out, code := runSecretFilesTest(t, secretFileSentinel, args...)
		if out != ok(`"error":"external"`) || code != 1 {
			t.Fatal(code, out)
		}
	}

	cfg.Services["worker"] = &config.Service{Secrets: []config.SecretGrant{{Name: "db", Target: "/run/secrets/db", Mode: 0440}}}
	if out, code := runSecretFilesTest(t, "", "requirements", "-p", "app"); code != 1 || out != ok(`"error":"invalid_request"`) {
		t.Fatal(code, out)
	}
	if out, code := runSecretFilesTest(t, "", status...); code != 0 || !strings.Contains(out, `"status":"conflicting_grants"`) {
		t.Fatal(code, out)
	}

	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		return nil, errors.New(secretFileSentinel)
	}
	if out, code := runSecretFilesTest(t, "", status...); code != 1 || out != ok(`"error":"unavailable"`) {
		t.Fatal(code, out)
	}
}
