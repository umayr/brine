package dill

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/brokerwire"
	"github.com/umayr/brine/internal/dillserve"
)

const goldens = "testdata/dill-0.25.0"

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

// Operation results are not any other Dill output. Every other decoder here
// must refuse them, including the successful ones and a future version.
func TestGoldenOperationResultsRefusedByOtherDecoders(t *testing.T) {
	type input struct {
		body []byte
		exit int
	}
	inputs := map[string]input{}
	for name, raw := range goldenFiles(t, "operation") {
		if name == "manifest.json" {
			inputs[name] = input{body: raw}
			continue
		}
		var fixture struct {
			Exit     int             `json:"expectedExit"`
			Expected json.RawMessage `json:"expected"`
		}
		if err := json.Unmarshal(raw, &fixture); err != nil || fixture.Expected == nil {
			t.Fatal(name, "no expected result", err)
		}
		inputs[name] = input{fixture.Expected, fixture.Exit}
	}
	future := bytes.Replace(inputs["success.json"].body, []byte("dill.operation/1"), []byte("dill.operation/999"), 1)
	inputs["synthetic future version"] = input{body: future}

	// A valid reference, so the broker decoders get as far as reading the input.
	id, digest := strings.Repeat("a", 32), "sha256:"+strings.Repeat("a", 64)
	ref := brokerwire.Reference{Handle: id, Scope: brokerwire.Scope{Registration: id, Stack: "app", Engine: "docker", TargetDigest: digest, SourceDigest: digest, ConfigDigest: digest, EndpointDigest: digest, PolicyRevision: digest, Generation: id}}
	if !ref.Valid() {
		t.Fatal("invalid reference")
	}
	for name, in := range inputs {
		if _, err := DecodePreflightResult(in.body); err == nil {
			t.Error(name, "decoded as preflight")
		}
		if _, err := DecodeBrokerReview(in.body, ref); err == nil {
			t.Error(name, "decoded as broker review")
		}
		if _, err := decodeLocalOutcome(in.body, id, ref, true); err == nil {
			t.Error(name, "decoded as broker outcome")
		}
		if err := parseValidateJSON(string(in.body)); err == nil {
			t.Error(name, "read as a valid configuration")
		}
		if _, err := brokerwire.Decode(bytes.NewReader(in.body)); err == nil {
			t.Error(name, "decoded as broker envelope")
		}
		if _, err := brokerwire.DecodeInputs(bytes.NewReader(in.body)); err == nil {
			t.Error(name, "decoded as broker inputs")
		}
		if _, err := brokerwire.DecodeRetirement(bytes.NewReader(in.body)); err == nil {
			t.Error(name, "decoded as broker retirement")
		}
		if _, err := dillserve.ParseCatalog(context.Background(), id, in.body); err == nil {
			t.Error(name, "decoded as snapshot catalog")
		}

		binary := filepath.Join(t.TempDir(), "dill")
		output := filepath.Join(filepath.Dir(binary), "stdout")
		if err := os.WriteFile(output, in.body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(binary, []byte("#!/bin/sh\ncat '"+output+"'\nexit "+strconv.Itoa(in.exit)+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		r := New(binary)
		r.Engine, r.Socket = "docker", "/tmp/never-contacted.sock"
		r.ResolveStack = func(string) (string, error) { return "synthetic", nil }
		if plan, err := r.Plan(context.Background(), "/tmp/synthetic.pkl"); err == nil || plan != nil {
			t.Error(name, "read as a plan")
		}
		if containers, err := r.PS(context.Background(), "/tmp/synthetic.pkl"); err == nil || containers != nil {
			t.Error(name, "read as a container list")
		}
	}
}
