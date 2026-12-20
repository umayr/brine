package dill

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const goldens = "testdata/dill-0.28.1"

func TestGoldensMatchBundledDill(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(dockerfile), "\nARG DILL_VERSION=")
	version, _, _ := strings.Cut(rest, "\n")
	if !found || goldens != "testdata/dill-"+version {
		t.Fatalf("goldens are %s but the Dockerfile bundles Dill %s; run make dill-goldens", goldens, version)
	}
}

func goldenFiles(t *testing.T, set string) map[string][]byte {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(goldens, set, "*"))
	if err != nil || len(paths) == 0 {
		t.Fatal("no goldens", set, err)
	}
	files := map[string][]byte{}
	for _, path := range paths {
		if files[filepath.Base(path)], err = os.ReadFile(path); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

// Every preflight result Dill publishes must decode, keep its reported values
// and mean the same thing to Brine.
func TestGoldenPreflightContract(t *testing.T) {
	results := map[string]struct {
		outcome, code string
		exit          int
	}{
		"preview-down-absent.json":      {"succeeded", "", 0},
		"preview-empty-start.json":      {"succeeded", "", 0},
		"preview-up-config-noop.json":   {"succeeded", "", 0},
		"preview-up-create.json":        {"succeeded", "", 0},
		"preview-up-recreate.json":      {"succeeded", "", 0},
		"preview-invalid-contract.json": {"invalid_input", "UNSUPPORTED_CONTRACT", 2},
		"preview-limit-failure.json":    {"failed", "PREFLIGHT_LIMIT_EXCEEDED", 1},
		"preview-metadata-unknown.json": {"unknown", "COORDINATION_COMMIT_FAILED", 1},
	}
	// Not preflight results: design inputs, or output Brine never requests.
	other := map[string]bool{"apply-mismatch.json": true, "argv.json": true, "canonical-vectors.json": true, "capabilities-supported.json": true, "capabilities-unsupported.json": true, "manifest.json": true, "negative-wire-cases.json": true}
	files := goldenFiles(t, "preflight")
	for name := range results {
		if files[name] == nil {
			t.Error(name, "missing")
		}
	}
	for name, raw := range files {
		var fixture struct {
			ExitCode int             `json:"exitCode"`
			Stdout   json.RawMessage `json:"stdout"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil {
			t.Error(name, err)
			continue
		}
		want, isResult := results[name]
		if !isResult {
			if !other[name] {
				t.Error(name, "has no contract: decode it here or say why Brine does not")
			}
			if fixture.Stdout != nil {
				if _, err := DecodePreflightResult(fixture.Stdout); err == nil {
					t.Error(name, "decoded as a preflight result")
				}
			}
			continue
		}
		got, err := DecodePreflightResult(fixture.Stdout)
		if err != nil {
			t.Error(name, err)
			continue
		}
		code := ""
		if len(got.Errors) > 0 {
			code = got.Errors[0].Code
		}
		if got.Outcome != want.outcome || code != want.code || fixture.ExitCode != want.exit {
			t.Error(name, "interpreted as", got.Outcome, code, fixture.ExitCode)
		}
		encoded, err := json.Marshal(got)
		var reported, kept any
		if err != nil || json.Unmarshal(fixture.Stdout, &reported) != nil || json.Unmarshal(encoded, &kept) != nil || !reflect.DeepEqual(reported, kept) {
			t.Error(name, "reported values changed", err)
		}
		// A later contract version is refused, not read as this one.
		future := bytes.Replace(fixture.Stdout, []byte(`"dill.preflight/1"`), []byte(`"dill.preflight/2"`), 1)
		if bytes.Equal(future, fixture.Stdout) {
			t.Error(name, "has no version to change")
		}
		if _, err := DecodePreflightResult(future); err == nil {
			t.Error(name, "accepted as a future version")
		}
	}
}
