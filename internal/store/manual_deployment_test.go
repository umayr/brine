package store

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManualIntentDurableRemoteOnlyRemoval(t *testing.T) {
	root := t.TempDir()
	s, err := NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	i := ManualDeploymentIntent{Host: "target", Target: strings.Repeat("a", 64), Stack: "absent", Mode: "remove", Request: strings.Repeat("b", 32), PriorRequest: strings.Repeat("c", 32), Journal: strings.Repeat("d", 32), Selection: "sha256:" + strings.Repeat("e", 64)}
	if err = s.SaveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	again, _ := NewFSStore(root)
	got, err := again.GetManualIntent(i.Request)
	if err != nil || got != i {
		t.Fatal(got, err)
	}
	next := i
	next.Request = strings.Repeat("f", 32)
	if again.SaveManualIntent(next) == nil {
		t.Fatal("overlap permitted")
	}
	wrong := i
	wrong.Journal = strings.Repeat("0", 32)
	if again.ResolveManualIntent(wrong) == nil {
		t.Fatal("foreign binding resolved")
	}
	if err = again.ResolveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	if err = again.SaveManualIntent(next); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(root, manualIntentFile)); err != nil {
		t.Fatal(err)
	}
	if _, err = again.ListManualIntents(); err == nil {
		t.Fatal("missing established ledger accepted")
	}
}
func TestManualIntentPreparedLedgerCompatibility(t *testing.T) {
	root := t.TempDir()
	s, err := NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	// Previous on-disk type, including exact field names and order.
	type legacyIntent struct {
		Host, Target, Stack, Mode, Request, PriorRequest, Journal, Selection, Stage, Manifest string
		Resolved                                                                              bool
	}
	old := legacyIntent{Host: "target", Target: strings.Repeat("a", 64), Stack: "other", Mode: "remove", Request: strings.Repeat("b", 32), PriorRequest: strings.Repeat("c", 32), Journal: strings.Repeat("d", 32), Selection: "sha256:" + strings.Repeat("e", 64)}
	oldBytes, err := json.Marshal([]legacyIntent{old})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, manualIntentFile)
	if err := os.WriteFile(path, oldBytes, 0600); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetManualIntent(old.Request)
	if err != nil || got.Mode != old.Mode || got.CandidateDigest != "" {
		t.Fatal(got, err)
	}
	readback, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(readback, oldBytes) {
		t.Fatal("legacy read changed ledger bytes", err)
	}
	i := ManualDeploymentIntent{Host: old.Host, Target: old.Target, Stack: "managed", Mode: ManualPreparedUpdate, Request: strings.Repeat("f", 32), PriorRequest: old.PriorRequest, Journal: old.Journal, Selection: old.Selection, Stage: strings.Repeat("1", 32), Manifest: strings.Repeat("2", 64), CandidateDigest: "sha256:" + strings.Repeat("3", 64)}
	for _, change := range []func(*ManualDeploymentIntent){
		func(i *ManualDeploymentIntent) { i.CandidateDigest = "" },
		func(i *ManualDeploymentIntent) { i.CandidateDigest = strings.ToUpper(i.CandidateDigest) },
		func(i *ManualDeploymentIntent) { i.PriorRequest = i.Request },
		func(i *ManualDeploymentIntent) { i.Stage = "" },
		func(i *ManualDeploymentIntent) { i.Mode = "update" },
	} {
		bad := i
		change(&bad)
		if s.SaveManualIntent(bad) == nil {
			t.Fatal("invalid prepared intent persisted")
		}
	}
	if err := s.SaveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	again, err := NewFSStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if recovered, err := again.GetManualIntent(i.Request); err != nil || recovered != i {
		t.Fatal("prepared intent did not survive reopen", recovered, err)
	}
	ordinary := i
	ordinary.Request, ordinary.Mode, ordinary.CandidateDigest = strings.Repeat("4", 32), "update", ""
	if again.SaveManualIntent(ordinary) == nil {
		t.Fatal("unresolved prepared intent did not block ordinary update")
	}
	wrong := i
	wrong.CandidateDigest = "sha256:" + strings.Repeat("5", 64)
	if again.ResolveManualIntent(wrong) == nil {
		t.Fatal("resolved the wrong candidate")
	}
	if err := again.ResolveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	readback, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(readback))
	dec.DisallowUnknownFields() // Previous reader's initial schema check.
	if err := dec.Decode(new([]legacyIntent)); err == nil {
		t.Fatal("legacy decoder did not refuse a ledger with a resolved prepared row")
	}
}

func TestManualIntentCorruptStateFailsClosed(t *testing.T) {
	for _, raw := range []string{"null", "null garbage", "{}", "[{\"unknown\":true}]"} {
		t.Run(raw, func(t *testing.T) {
			root := t.TempDir()
			s, _ := NewFSStore(root)
			if err := os.WriteFile(filepath.Join(root, manualIntentFile), []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ListManualIntents(); err == nil {
				t.Fatal("corruption accepted")
			}
		})
	}
}

func TestManualIntentResolveRecordsRefusal(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	i := ManualDeploymentIntent{Host: "demo", Target: strings.Repeat("a", 64), Stack: "demo", Mode: "stop", Request: strings.Repeat("1", 32), PriorRequest: strings.Repeat("2", 32), Journal: strings.Repeat("3", 32), Selection: "sha256:" + strings.Repeat("4", 64)}
	if err := s.SaveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	bad := i
	bad.Refusal = "OTHER"
	if s.ResolveManualIntent(bad) == nil {
		t.Fatal("unknown refusal code accepted")
	}
	i.Refusal = "NOT_ELIGIBLE"
	if err := s.ResolveManualIntent(i); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetManualIntent(i.Request)
	if err != nil || !got.Resolved || got.Refusal != "NOT_ELIGIBLE" {
		t.Fatalf("%+v %v", got, err)
	}
}
