//go:build unix

package dill

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/umayr/brine/internal/secretbindings"
)

var ErrAlphaDisabled = errors.New("Alpha functionality is disabled")
var ErrSecretUnavailable = errors.New("strict secret functionality is disabled")
var ErrSecretApplyFailed = errors.New("checked deployment failed; partial changes may have occurred")

// SecretRunner invokes only the paired Alpha interface. Callers must share the
// coordinator with every operation that can modify a deployment workspace.
type SecretRunner struct {
	Runner                                    *Runner
	State                                     *secretbindings.Store
	Coordinator                               *secretbindings.Coordinator
	Engine, Socket, Policy, Target, PklBinary string
}

// SecretFeaturesDisabled is shared by direct runners and HTTP handlers.
func SecretFeaturesDisabled() bool { return true }

func (s *SecretRunner) valid() bool {
	return !SecretFeaturesDisabled() && s != nil && s.Runner != nil && s.State != nil && s.Coordinator != nil && (s.Engine == "docker" || s.Engine == "podman") && filepath.IsAbs(s.Socket) && filepath.Clean(s.Socket) == s.Socket && filepath.IsAbs(s.Policy) && filepath.Clean(s.Policy) == s.Policy && (s.PklBinary == "" || filepath.IsAbs(s.PklBinary))
}
func (s *SecretRunner) command(ctx context.Context, args ...string) (*exec.Cmd, func(), error) {
	cmd, cleanup, err := s.Runner.command(ctx, args...)
	if err != nil {
		return nil, nil, err
	}
	cmd.Env = append(cmd.Env, "DILL_SECRET_POLICY="+s.Policy)
	if s.PklBinary != "" {
		for i, entry := range cmd.Env {
			if strings.HasPrefix(entry, "DILL_PKL_PATH=") {
				cmd.Env = append(cmd.Env[:i], cmd.Env[i+1:]...)
				break
			}
		}
		cmd.Env = append(cmd.Env, "DILL_PKL_PATH="+s.PklBinary)
	}
	return cmd, cleanup, nil
}

type secretOutput struct {
	buf      bytes.Buffer
	max      int
	overflow bool
}

func (o *secretOutput) Write(p []byte) (int, error) {
	if len(p) > o.max-o.buf.Len() {
		o.overflow = true
		return 0, ErrSecretUnavailable
	}
	return o.buf.Write(p)
}
func (s *SecretRunner) capture(ctx context.Context, args ...string) ([]byte, int, error) {
	return s.captureInput(ctx, nil, args...)
}
func (s *SecretRunner) captureInput(ctx context.Context, input *string, args ...string) ([]byte, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	cmd, cleanup, err := s.command(ctx, args...)
	if err != nil {
		return nil, 0, ErrSecretUnavailable
	}
	defer cleanup()
	if input != nil {
		cmd.Stdin = strings.NewReader(*input)
	}
	out := secretOutput{max: 256 * 1024}
	cmd.Stdout = &out
	err = cmd.Run()
	if out.overflow || ctx.Err() != nil {
		return nil, 0, ErrSecretUnavailable
	}
	if err != nil {
		if !isExitCode(err, 1) {
			return nil, 0, ErrSecretUnavailable
		}
		return out.buf.Bytes(), 1, nil
	}
	return out.buf.Bytes(), 0, nil
}
func strictObject(data []byte, allowed ...string) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, ErrSecretUnavailable
	}
	d := json.NewDecoder(bytes.NewReader(data))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return nil, ErrSecretUnavailable
	}
	keys := map[string]bool{}
	for _, k := range allowed {
		keys[k] = true
	}
	m := map[string]json.RawMessage{}
	for d.More() {
		t, e := d.Token()
		k, ok := t.(string)
		if e != nil || !ok || !keys[k] {
			return nil, ErrSecretUnavailable
		}
		if _, exists := m[k]; exists {
			return nil, ErrSecretUnavailable
		}
		var v json.RawMessage
		if d.Decode(&v) != nil {
			return nil, ErrSecretUnavailable
		}
		m[k] = v
	}
	tok, err = d.Token()
	if err != nil || tok != json.Delim('}') || len(m) != len(allowed) {
		return nil, ErrSecretUnavailable
	}
	if _, err = d.Token(); err != io.EOF {
		return nil, ErrSecretUnavailable
	}
	return m, nil
}
func parseProof(data []byte) (string, error) {
	m, err := strictObject(data, "contract", "proof")
	if err != nil {
		return "", err
	}
	var contract, proof string
	if len(m["contract"]) == 0 || m["contract"][0] != '"' || json.Unmarshal(m["contract"], &contract) != nil || contract != "dill.alpha-secrets-preview/1" || len(m["proof"]) == 0 || m["proof"][0] != '"' || json.Unmarshal(m["proof"], &proof) != nil {
		return "", ErrSecretUnavailable
	}
	b, err := base64.RawURLEncoding.DecodeString(proof)
	if err != nil || len(b) != 32 || base64.RawURLEncoding.EncodeToString(b) != proof {
		return "", ErrSecretUnavailable
	}
	return proof, nil
}
func parseSecretPlan(data []byte, exit int) (*PlanResult, error) {
	m, err := strictObject(data, "changes", "summary")
	if err != nil || len(m["changes"]) == 0 || m["changes"][0] != '[' || len(m["summary"]) == 0 || m["summary"][0] != '{' {
		return nil, ErrSecretUnavailable
	}
	summary, err := strictObject(m["summary"], "create", "recreate", "remove", "noop")
	if err != nil {
		return nil, ErrSecretUnavailable
	}
	for _, raw := range summary {
		var n int
		if string(raw) == "null" || json.Unmarshal(raw, &n) != nil || n < 0 {
			return nil, ErrSecretUnavailable
		}
	}
	var changes []json.RawMessage
	if json.Unmarshal(m["changes"], &changes) != nil {
		return nil, ErrSecretUnavailable
	}
	for _, raw := range changes {
		change, e := strictObject(raw, "service", "kind", "diffs")
		if e != nil {
			return nil, ErrSecretUnavailable
		}
		for _, key := range []string{"service", "kind"} {
			if len(change[key]) == 0 || change[key][0] != '"' {
				return nil, ErrSecretUnavailable
			}
		}
		if string(change["diffs"]) != "null" {
			if len(change["diffs"]) == 0 || change["diffs"][0] != '[' {
				return nil, ErrSecretUnavailable
			}
			var diffs []json.RawMessage
			if json.Unmarshal(change["diffs"], &diffs) != nil {
				return nil, ErrSecretUnavailable
			}
			for _, diff := range diffs {
				fields, e := strictObject(diff, "field", "before", "after")
				if e != nil {
					return nil, ErrSecretUnavailable
				}
				for _, v := range fields {
					if len(v) == 0 || v[0] != '"' {
						return nil, ErrSecretUnavailable
					}
				}
			}
		}
	}
	var result PlanResult
	if json.Unmarshal(data, &result) != nil {
		return nil, ErrSecretUnavailable
	}
	counts := PlanSummary{}
	for _, c := range result.Changes {
		if c.Service == "" {
			return nil, ErrSecretUnavailable
		}
		switch c.Kind {
		case "create":
			counts.Create++
		case "recreate":
			counts.Recreate++
		case "remove":
			counts.Remove++
		case "noop":
			counts.Noop++
		default:
			return nil, ErrSecretUnavailable
		}
	}
	if counts != result.Summary || (exit == 0 && result.ChangeCount() != 0) || (exit == 1 && result.ChangeCount() == 0) {
		return nil, ErrSecretUnavailable
	}
	return &result, nil
}

// Retired strict-secret entrypoints are rejection-only compatibility boundaries.
// They must not acquire locks, evaluate source, spawn children or modify state.
func (s *SecretRunner) Preview(context.Context, string, string, string) (*PlanResult, error) {
	return nil, ErrSecretUnavailable
}
func (s *SecretRunner) PreviewLocked(context.Context, string, string, string) (*PlanResult, string, error) {
	return nil, "", ErrSecretUnavailable
}
func (s *SecretRunner) ApplyActive(context.Context, string, string, string) error {
	return ErrSecretUnavailable
}
func (s *SecretRunner) ConfirmAndApply(context.Context, string, string, string, string) error {
	return ErrSecretUnavailable
}
func (s *SecretRunner) ConfirmAndApplyLocked(context.Context, string, string, string, string) error {
	return ErrSecretUnavailable
}
func (s *SecretRunner) CheckActive(context.Context, string, string, string) error {
	return ErrSecretUnavailable
}
func (s *SecretRunner) CheckDraft(context.Context, string, string, string) error {
	return ErrSecretUnavailable
}
func (s *SecretRunner) CheckLocked(context.Context, string, string, string, bool) error {
	return ErrSecretUnavailable
}

// Kept for the coordinator admission regression tests, not an execution path.
func (s *SecretRunner) lockAdmission(ctx context.Context, id string) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return s.Coordinator.LockContext(ctx, id)
}
