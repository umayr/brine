package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/digestkey"
	"github.com/umayr/brine/dill/internal/plan"
	"github.com/umayr/brine/dill/internal/preflight"
)

// A preview under an agent key publishes nothing an offline guesser can
// reproduce, stays stable, still binds apply, and makes older previews stale.
func TestAgentKeyedPreview(t *testing.T) {
	const secret = "SENTINEL-AGENT-KEY-9d3a71"
	t.Cleanup(func() { digestkey.Set(nil) })
	f := newCoordinatedDocker(t, true)
	cfg := syntheticConfig()
	for _, svc := range cfg.Services {
		svc.Environment = map[string]string{"DB_PASSWORD": secret}
	}
	useSyntheticConfig(t, cfg)
	args := namedPreviewArgs(f, "up")
	preview := func(key []byte) (preflight.Result, string) {
		digestkey.Set(key)
		var out bytes.Buffer
		if err := runNamedPreview(context.Background(), args, &out); err != nil {
			t.Fatalf("preview %v %s", err, out.String())
		}
		var result preflight.Result
		if err := json.Unmarshal(out.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result, out.String()
	}
	apply := func(selection string) (string, int) {
		bound := append([]string{}, args...)
		bound[2] = "dill.operation/1"
		bound = append(bound, "--preflight-contract", preflight.Version, "--expect-preflight", selection)
		result, code, _ := captureOperation(t, "", bound)
		if len(result.Errors) != 0 {
			return result.Errors[0].Code, code
		}
		return result.Outcome, code
	}
	keyA, keyB := bytes.Repeat([]byte{1}, digestkey.Size), bytes.Repeat([]byte{2}, digestkey.Size)
	plain, _ := preview(nil)
	first, output := preview(keyA)
	again, _ := preview(keyA)
	other, _ := preview(keyB)
	for _, guessable := range []string{*plain.InputDigest, *plain.SelectionDigest, secret} {
		if strings.Contains(output, strings.TrimPrefix(guessable, "sha256:")) {
			t.Fatal("keyed preview publishes a reproducible value")
		}
	}
	if *first.InputDigest != *again.InputDigest || *first.SelectionDigest != *again.SelectionDigest {
		t.Fatal("same key and input gave different digests")
	}
	if *first.InputDigest == *other.InputDigest || *first.SelectionDigest == *other.SelectionDigest {
		t.Fatal("two agents gave the same digest")
	}
	digestkey.Set(keyA)
	if outcome, code := apply(*plain.SelectionDigest); outcome != "PREFLIGHT_MISMATCH" || code != 1 {
		t.Fatal("unkeyed preview from before the upgrade was not refused", outcome, code)
	}
	if outcome, code := apply(*first.SelectionDigest); outcome != "succeeded" || code != 0 {
		t.Fatal("keyed preview did not apply", outcome, code)
	}
}

func TestReviewPlanConfigHashesAreKeyed(t *testing.T) {
	t.Cleanup(func() { digestkey.Set(nil) })
	digestkey.Set(bytes.Repeat([]byte{1}, digestkey.Size))
	before, after := strings.Repeat("a", 64), strings.Repeat("b", 64)
	p := &plan.Plan{Changes: []plan.Change{{Service: "web", Diffs: []plan.FieldDiff{
		{Field: "config_hash", Before: before, After: after},
		{Field: "image", Before: "a:1", After: "a:2"},
	}}}}
	sealPlanHashes(p)
	hash := p.Changes[0].Diffs[0]
	if len(hash.Before) != 64 || len(hash.After) != 64 || hash.Before == before || hash.After == after || hash.Before == hash.After {
		t.Fatalf("config hashes not keyed: %+v", hash)
	}
	if p.Changes[0].Diffs[1].After != "a:2" {
		t.Fatal("other fields changed")
	}
}
