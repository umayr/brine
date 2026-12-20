package dill

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func TestPreflightAdditionalCoherence(t *testing.T) {
	cases := map[string]func(map[string]any){
		"missingTarget":        func(m map[string]any) { m["target"] = nil },
		"emptyQualifiedDigest": func(m map[string]any) { m["target"].(map[string]any)["qualifiedIdentityDigest"] = "" },
		"selectorOnly":         func(m map[string]any) { m["target"].(map[string]any)["qualifiedIdentityDigest"] = nil },
		"badTargetEngine":      func(m map[string]any) { m["target"].(map[string]any)["engine"] = "podman" },
		"badOperationID":       func(m map[string]any) { m["operationId"] = "op_short" },
		"badOperation":         func(m map[string]any) { m["operation"] = "rm" },
		"badStack":             func(m map[string]any) { m["stack"] = "invalid stack" },
		"unknownOutcome":       func(m map[string]any) { m["outcome"] = "changes" },
		"engineWrites":         func(m map[string]any) { m["engineEffects"] = "complete" },
		"noCoordination":       func(m map[string]any) { m["coordinationEffects"] = "none" },
		"uppercaseDigest":      func(m map[string]any) { m["selectionDigest"] = "sha256:" + strings.Repeat("A", 64) },
		"doublePrefixDigest":   func(m map[string]any) { m["selectionDigest"] = "sha256:sha256:" + strings.Repeat("a", 64) },
		"wrongScope":           func(m map[string]any) { preflightScope(m, "network")["scope"] = "all-networks" },
		"incompleteScope":      func(m map[string]any) { preflightScope(m, "volumes")["complete"] = false },
		"noNetwork": func(m map[string]any) {
			m["resources"] = []any{preflightRow(m, 0), preflightRow(m, 2)}
			preflightScope(m, "network")["count"] = 0
		},
		"twoNetworks": func(m map[string]any) {
			n := map[string]any{}
			for k, v := range preflightRow(m, 1) {
				n[k] = v
			}
			n["name"] = "other"
			n["identity"] = "other"
			m["resources"] = append(preflightRows(m), n)
			preflightScope(m, "network")["count"] = 2
		},
		"volumeEnsureWithoutConsumer": func(m map[string]any) {
			m["resources"] = []any{preflightRow(m, 1), preflightRow(m, 2)}
			preflightScope(m, "containers")["count"] = 0
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) { m := preflightBase(t); change(m); preflightReject(t, preflightJSON(t, m)) })
	}
	f := preflightFixtureRead(t, "preview-limit-failure.json")
	for _, field := range []string{"inputDigest", "selectionDigest", "resources", "coverage", "resourcesTruncated", "errors"} {
		t.Run("failure/"+field, func(t *testing.T) {
			var m map[string]any
			_ = json.Unmarshal(f.Stdout, &m)
			switch field {
			case "inputDigest", "selectionDigest":
				m[field] = "sha256:" + strings.Repeat("a", 64)
			case "resources":
				m[field] = preflightBase(t)[field]
			case "coverage":
				m[field] = preflightBase(t)[field]
			case "resourcesTruncated":
				m[field] = false
			case "errors":
				m[field] = []any{}
			}
			preflightReject(t, preflightJSON(t, m))
		})
	}
	for _, code := range []string{"PREFLIGHT_MISMATCH", "SDK_SENTINEL", "CONFIG_INVALID"} {
		var m map[string]any
		_ = json.Unmarshal(f.Stdout, &m)
		m["errors"] = []any{map[string]any{"code": code, "message": "sentinel /private/path"}}
		preflightReject(t, preflightJSON(t, m))
	}
}

func TestPreflightSyntheticInputCommitmentSeparation(t *testing.T) {
	b, e := os.ReadFile("testdata/dill-0.28.1/preflight/canonical-vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Input struct {
			Payload  json.RawMessage
			Expected string
		}
	}
	if json.Unmarshal(b, &f) != nil {
		t.Fatal("fixture")
	}
	digest := func(m map[string]any) string {
		sum := sha256.Sum256(append([]byte("dill.effective-input/1\x00"), preflightJSON(t, m)...))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	for _, field := range []string{"desiredConfigHash", "preparedImageId", "dependsOn", "flags", "services"} {
		// UseNumber avoids float conversion of the canonical timeout integer.
		d := json.NewDecoder(bytes.NewReader(f.Input.Payload))
		d.UseNumber()
		var m map[string]any
		if d.Decode(&m) != nil {
			t.Fatal("payload")
		}
		if digest(m) != f.Input.Expected {
			t.Fatal("invalid baseline")
		}
		service := m["services"].([]any)[0].(map[string]any)
		switch field {
		case "desiredConfigHash":
			service[field] = strings.Repeat("9", 64)
		case "preparedImageId":
			service[field] = "sha256:" + strings.Repeat("9", 64)
		case "dependsOn":
			service[field] = []any{"synthetic-db"}
		case "flags":
			m[field].(map[string]any)["forceRecreate"] = true
		case "services":
			m[field] = []any{}
		}
		if digest(m) == f.Input.Expected {
			t.Fatal("lost commitment", field)
		}
	}
}

func FuzzPreflightDecode(f *testing.F) {
	for _, name := range []string{"preview-up-create.json", "preview-up-recreate.json", "preview-empty-start.json", "preview-metadata-unknown.json", "preview-limit-failure.json", "preview-invalid-contract.json"} {
		b, e := os.ReadFile("testdata/dill-0.28.1/preflight/" + name)
		if e != nil {
			f.Fatal(e)
		}
		var v preflightFixture
		if json.Unmarshal(b, &v) != nil {
			f.Fatal("fixture")
		}
		f.Add([]byte(v.Stdout))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		r, e := DecodePreflightResult(b)
		if e != nil {
			if e != ErrPreflightContract || r != nil {
				t.Fatal("unsafe error")
			}
			return
		}
		if r == nil {
			t.Fatal("missing result")
		}
	})
}
