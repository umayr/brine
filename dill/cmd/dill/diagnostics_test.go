package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type logFixture struct {
	*fakeEngine
	calls int
}

func (f *logFixture) Logs(_ context.Context, id string, o orchestrator.LogOptions, w io.Writer) error {
	f.calls++
	if id != "app_web" || o.Follow || o.Tail != 200 {
		return io.ErrUnexpectedEOF
	}
	_, e := io.WriteString(w, strings.Repeat("x", 300<<10))
	return e
}
func readBundle(t *testing.T, path string) map[string][]byte {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	s, _ := file.Stat()
	if s.Mode().Perm() != 0600 {
		t.Fatal("unsafe mode")
	}
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		files[h.Name] = b
	}
}

// A recipe with secrets is described also while a file is missing, which the
// report then says.
func TestDiagnosticsOfARecipeWithSecrets(t *testing.T) {
	t.Setenv("DILL_SECRETS_DIR", "/nonexistent/secrets")
	s := newSecretSpy()
	s.owned("demo_app", "app")
	s.live["demo_app"].SystemLabels[orchestrator.SecretFilesLabel] = "1"
	s.statuses["demo_app"] = &orchestrator.ContainerStatus{State: "running"}
	out := filepath.Join(t.TempDir(), "dump.tar.gz")
	if err := runSecretStack(t, s, "diagnostics", "--output", out); err != nil {
		t.Fatal(err)
	}
	report := string(readBundle(t, out)["report.json"])
	if !strings.Contains(report, `"service": "app"`) || !strings.Contains(report, "db (missing)") || strings.Contains(report, "plannedChanges") {
		t.Fatal(report)
	}
}

func TestDiagnosticsLocalBundle(t *testing.T) {
	f := &logFixture{fakeEngine: newFakeEngine()}
	f.statuses["app_web"] = &orchestrator.ContainerStatus{State: "running", Status: "sensitive-status-marker"}
	cfg := testConfig()
	cfg.Services["web"].Environment = map[string]string{"SECRET": "sensitive-env-marker"}
	withTestRuntime(t, f, cfg, func() {
		for _, logs := range []bool{false, true} {
			out := filepath.Join(t.TempDir(), "dump.tar.gz")
			args := []string{"--output", out}
			if logs {
				args = append(args, "--include-logs", "web")
			}
			if err := runDiagnostics(context.Background(), commandOptions{}, args); err != nil {
				t.Fatal(err)
			}
			files := readBundle(t, out)
			report := files["report.json"]
			if len(report) == 0 || bytes.Contains(report, []byte("sensitive-")) {
				t.Fatal("unexpected diagnostics metadata")
			}
			if logs {
				if len(files["logs/000.log"]) != 256<<10 || !bytes.Contains(report, []byte(`"partial": true`)) {
					t.Fatal("missing bounded log")
				}
			} else if len(files) != 1 || f.calls != 0 {
				t.Fatal("default read logs")
			}
			if err := runDiagnostics(context.Background(), commandOptions{}, args); err == nil {
				t.Fatal("overwrote existing bundle")
			}
		}
	})
}
