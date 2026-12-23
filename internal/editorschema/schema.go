// Package editorschema reads Dill's schema into the data the stack editor's
// suggestions, help and quick checks work from.
package editorschema

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

//go:embed reflect.pkl
var script string

// Built is the data of the schema this Brine was built from, dill/dill.pkl.
// The editor bundle holds the same file.
//
//go:embed schema.json
var Built []byte

const maxOutput = 1 << 20

// Reflect reads the schema at module, a file: or package: URI that the caller
// trusts, with the Pkl at pkl. Pkl is given no environment and may fetch only
// what module names.
func Reflect(ctx context.Context, pkl, cacheDir, module string) ([]byte, error) {
	if strings.ContainsAny(module, "\"\\\n") {
		return nil, errors.New("schema address is not usable")
	}
	dir, err := os.MkdirTemp("", "brine-schema-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "reflect.pkl")
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(script, "{{MODULE}}", module)), 0o600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, pkl, "eval", "--settings", "pkl:settings", "--cache-dir", cacheDir, "--no-project", "--omit-project-settings", path)
	cmd.Dir = dir
	cmd.Env = []string{}
	var out, problem bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &problem
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("read the schema: %w: %.500s", err, problem.String())
	}
	if out.Len() > maxOutput {
		return nil, errors.New("read the schema: the result is too large")
	}
	return out.Bytes(), nil
}
