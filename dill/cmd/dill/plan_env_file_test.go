package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestPlanDiffMissingEnvFileJSON(t *testing.T) {
	oldLoader := configLoader
	defer func() { configLoader = oldLoader }()
	configLoader = func(context.Context, string, bool) (*config.DillConfig, error) {
		t.Fatal("evaluator must not run for a missing env file")
		return nil, nil
	}
	path := filepath.Join(t.TempDir(), "missing.env")
	for _, command := range []string{"plan", "diff"} {
		for _, global := range []bool{true, false} {
			args := []string{command, "--env-file", path, "--format", "json"}
			if global {
				args = []string{"--env-file", path, command, "--format", "json"}
			}
			out, _, err := captureCommand(t, "", func() error { return run(args) })
			var result struct {
				Kind  string `json:"kind"`
				Error string `json:"error"`
			}
			if exitCodeFor(err) != 1 || json.Unmarshal([]byte(out), &result) != nil || result.Kind != "operational_failure" || !strings.Contains(result.Error, "loading env file") {
				t.Errorf("args=%v err=%v output=%q", args, err, out)
			}
		}
	}
}

func TestEnvFileCannotSetOperatorOwnedSettings(t *testing.T) {
	for _, key := range []string{"DILL_PKL_PATH", "DILL_SECRET_POLICY"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			os.Unsetenv(key)
			path := filepath.Join(t.TempDir(), "project.env")
			if err := os.WriteFile(path, []byte("SAFE=1\n"+key+"=/project/chosen\n"), 0600); err != nil {
				t.Fatal(err)
			}
			err := loadEnvFile(path)
			if err == nil || !strings.Contains(err.Error(), key) {
				t.Fatalf("env file set operator-owned setting: %v", err)
			}
			if v, ok := os.LookupEnv(key); ok {
				t.Fatalf("%s leaked into process environment: %q", key, v)
			}
		})
	}
}
