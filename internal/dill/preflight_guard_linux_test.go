//go:build linux

package dill

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
)

// Linux-only synthetic process regression: a fully valid local config makes the
// old missing-guard path reach discovery. No real Dill, socket, engine or Pkl.
func TestPreflightLinuxMissingGuardsNeverLaunch(t *testing.T) {
	for _, strict := range []bool{false, true} {
		for _, source := range []bool{false, true} {
			for _, action := range []bool{false, true} {
				if source && action {
					continue
				}
				t.Run(fmtGuardCase(strict, source, action), func(t *testing.T) {
					r, log := consumerScript(t, consumerDiscovery(true), nil, 0, "")
					dir := t.TempDir()
					if err := os.Chmod(dir, 0700); err != nil {
						t.Fatal(err)
					}
					r.QualifiedOperation = &QualifiedOperationConfig{StateDir: dir, Layout: "native-local-docker-v1", DaemonID: "synthetic-daemon"}
					if strict {
						r.StrictActions = preflightStrictStub{}
					}
					if source {
						r.CheckSource = func(string) error { return nil }
					}
					if action {
						r.BeforeLegacyAction = func(context.Context, string) error { return nil }
					}
					endpoint, err := normalizeOperationSocket(r.Socket)
					if err != nil {
						t.Fatal(err)
					}
					binding := PreflightBinding{Stack: "app", Operation: "up", Engine: "docker", EndpointDigest: operationDigest(endpoint), QualifiedIdentityDigest: operationDigest("dill-local-docker-v1\x00" + r.QualifiedOperation.DaemonID)}
					obs := &previewTestObserver{}
					if _, err = r.PreviewPreflight(context.Background(), "synthetic", "up", false, binding, obs); err == nil {
						t.Fatal("preview accepted missing guard")
					}
					if _, err = os.Stat(log); !os.IsNotExist(err) {
						t.Fatal("preview launched child before guards")
					}
					persisted := false
					calls := 0
					observer := testObserver{start: func() error { return nil }, finish: func(OperationInvocation) error { persisted = true; return nil }}
					var out bytes.Buffer
					_, err = r.ApplyBoundPreflight(WithOperationObserver(context.Background(), observer), "synthetic", nil, binding, false, observerWriter{t: t, terminal: &persisted, calls: &calls, output: &out})
					if err != ErrAlphaDisabled || persisted || calls != 0 {
						t.Fatalf("apply err=%v persisted=%v markers=%d", err, persisted, calls)
					}
					if _, err = os.Stat(log); !os.IsNotExist(err) {
						t.Fatal("apply launched child before guards")
					}
				})
			}
		}
	}
}

type observerWriter struct {
	t        *testing.T
	terminal *bool // successful persistence, not merely callback entry
	calls    *int
	output   *bytes.Buffer
	fail     bool
}

func (w observerWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	*w.calls++
	if !*w.terminal {
		w.t.Error("HTTP write occurred without successful terminal persistence")
	}
	if w.fail {
		return 0, errors.New("delivery lost")
	}
	if w.output != nil {
		return w.output.Write(p)
	}
	return len(p), nil
}

func fmtGuardCase(strict, source, action bool) string {
	flag := func(b bool) string {
		if b {
			return "set"
		}
		return "nil"
	}
	return "strict-" + flag(strict) + "/source-" + flag(source) + "/action-" + flag(action)
}
