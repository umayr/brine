package agentcmd

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/umayr/brine/dill/internal/digestkey"
	"github.com/umayr/brine/dill/internal/envfile"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

const (
	envFileLimit  = 1 << 20  // whole file
	envValueLimit = 64 << 10 // one value
)

// errEnvFile is the only thing a failed operator env file reports. It never
// carries a path, key or value.
var errEnvFile = errors.New("operator environment file unavailable")

// stackEnvs holds the operator's dotenv files. The default file applies to
// every stack without its own entry; a per-stack file replaces the default.
// Only agent flags populate it: no staged project, Brine request or journal
// entry can choose a path. A nil *stackEnvs configures nothing.
type stackEnvs struct {
	def    string
	stacks map[string]string
	// digestKey is the agent's hex digest key, added to every child that
	// evaluates a stack.
	digestKey string
	// secretsDir is where every child finds the target's secret files.
	secretsDir string
}

func (e *stackEnvs) setDefault(path string) error {
	if e.def != "" || !cleanAbs(path) {
		return errors.New("--https-env-file must be given once as an absolute clean path")
	}
	e.def = path
	return nil
}

func (e *stackEnvs) addStack(v string) error {
	stack, path, ok := strings.Cut(v, "=")
	if !ok || !validDeployStack(stack) || !cleanAbs(path) {
		return errors.New("--https-stack-env-file requires STACK=PATH with a valid stack name and an absolute clean path")
	}
	if _, dup := e.stacks[stack]; dup {
		return errors.New("--https-stack-env-file repeats a stack")
	}
	if e.stacks == nil {
		e.stacks = map[string]string{}
	}
	e.stacks[stack] = path
	return nil
}

func (e *stackEnvs) configured() bool { return e != nil && (e.def != "" || len(e.stacks) != 0) }

func cleanAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

func (e *stackEnvs) path(stack string) string {
	if e == nil {
		return ""
	}
	if p, ok := e.stacks[stack]; ok {
		return p
	}
	return e.def
}

// check reads every configured file once, for agent startup.
func (e *stackEnvs) check() error {
	if !e.configured() {
		return nil
	}
	seen := map[string]bool{}
	for _, p := range append([]string{e.def}, mapValues(e.stacks)...) {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if _, err := readEnvFile(p); err != nil {
			var reserved reservedKeyError
			if errors.As(err, &reserved) {
				return fmt.Errorf("operator environment file may not set %s", reserved.key)
			}
			return errors.New("operator environment file must be a valid private regular file owned by the agent user")
		}
	}
	return nil
}

func mapValues(m map[string]string) []string {
	var out []string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// child returns the clean child environment for stack: the operator pairs
// first, then base. Go keeps the last duplicate, so agent entries win; reserved
// keys are also rejected at read time, so no overlap is possible. A stack with
// no file gets base unchanged. The file is read fresh on every call.
func (e *stackEnvs) child(stack string, base []string) ([]string, error) {
	if e != nil && e.digestKey != "" {
		base = append(base, digestkey.Env+"="+e.digestKey)
	}
	if e != nil && e.secretsDir != "" {
		base = append(base, secretfiles.RootEnv+"="+e.secretsDir)
	}
	p := e.path(stack)
	if p == "" {
		return base, nil
	}
	pairs, err := readEnvFile(p)
	if err != nil {
		return nil, errEnvFile
	}
	// A repeated key keeps its first value, as the CLI's --env-file does.
	out := make([]string, 0, len(pairs)+len(base))
	seen := make(map[string]bool, len(pairs))
	for _, kv := range pairs {
		if seen[kv.Key] {
			continue
		}
		seen[kv.Key] = true
		out = append(out, kv.Key+"="+kv.Value)
	}
	return append(out, base...), nil
}

func readEnvFile(path string) ([]envfile.Pair, error) {
	if !cleanAbs(path) {
		return nil, errEnvFile
	}
	raw, err := readPrivateHTTPSFile(path, envFileLimit)
	if err != nil {
		return nil, errEnvFile
	}
	pairs, err := envfile.Parse(bytes.NewReader(raw))
	if err != nil {
		return nil, errEnvFile
	}
	for _, kv := range pairs {
		if validEnvKeySyntax(kv.Key) && reservedAgentEnvKey(kv.Key) {
			return nil, reservedKeyError{kv.Key}
		}
		if !validEnvKeySyntax(kv.Key) || len(kv.Value) > envValueLimit || strings.ContainsRune(kv.Value, 0) {
			return nil, errEnvFile
		}
	}
	return pairs, nil
}

// reservedKeyError names only a key, never a value. It stays inside the agent:
// startup reports it; operations collapse it to errEnvFile.
type reservedKeyError struct{ key string }

func (e reservedKeyError) Error() string { return errEnvFile.Error() }

func validEnvKeySyntax(k string) bool {
	if k == "" {
		return false
	}
	for i := 0; i < len(k); i++ {
		c := k[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// reservedAgentEnvKey reports keys the agent sets itself or that change how
// the child or its loaders behave.
func reservedAgentEnvKey(k string) bool {
	if k == "PATH" || k == "HOME" || k == "LANG" {
		return true
	}
	for _, prefix := range []string{"DILL_", "LC_", "XDG_", "LD_", "DYLD_", "PKL_"} {
		if strings.HasPrefix(k, prefix) {
			return true
		}
	}
	return false
}
