package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestNamedPreparedCaptureKeepsPreviewAndEvidenceOnOneInvocation(t *testing.T) {
	for _, variant := range []string{"exact", "private child", "explicit unix scheme", "changed owner", "unsafe input", "force not reviewed", "terminal write fails"} {
		t.Run(variant, func(t *testing.T) {
			f := newCoordinatedDocker(t, true)
			cfg := syntheticConfig()
			cfg.Services["web"].Image = "docker.io/library/alpine@sha256:" + strings.Repeat("1", 64)
			if variant == "unsafe input" {
				cfg.Services["web"].Command = []string{"false"}
			}
			useSyntheticConfig(t, cfg)
			a := namedPreviewArgs(f, "up")
			a[len(a)-1] = "brine"
			if variant == "explicit unix scheme" {
				for i := range a {
					if a[i] == f.socket {
						a[i] = "unix://" + f.socket
					}
				}
			}
			a = append(a, "--pull=never", "--no-prune")
			if variant == "force not reviewed" {
				a = append(a, "--force-recreate")
			}
			owned := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "app_web", ID: strings.Repeat("a", 64)}, {Kind: "network", Name: "app", ID: strings.Repeat("e", 64)}}}
			if variant == "changed owner" {
				owned.Resources[0].ID = strings.Repeat("9", 64)
			}
			evidenceReads := 0
			f.mu.Lock()
			f.preparedRepo = cfg.Services["web"].Image
			f.preparedNetworkRead = func() {
				evidenceReads++ // protected by the fixture's HTTP handler lock
				heads, err := filepath.Glob(filepath.Join(f.stateDir, "*.json"))
				if err != nil || len(heads) < 3 {
					t.Error("evidence read outside an established coordination session")
					return
				}
				for _, path := range heads {
					b, e := os.ReadFile(path)
					var head coordination.Record
					if e != nil || json.Unmarshal(b, &head) != nil || head.State != "in_progress" {
						t.Error("evidence read outside the in-progress coordination session")
					}
				}
			}
			f.mu.Unlock()
			if variant == "terminal write fails" {
				saved := finishNamedSession
				finishNamedSession = func(*coordination.Session, string, string) error {
					return errors.New("injected terminal write failure")
				}
				t.Cleanup(func() { finishNamedSession = saved })
			}
			var bound prepared.BoundUpdate
			var err error
			if variant == "private child" {
				in, err := prepared.EncodeCaptureOwnership(owned)
				if err != nil {
					t.Fatal(err)
				}
				var out bytes.Buffer
				if err := runPreparedCaptureChild(context.Background(), a, bytes.NewReader(in), &out); err != nil {
					t.Fatal(err)
				}
				bound, err = prepared.DecodeCaptureUpdate(out.Bytes())
				if err != nil {
					t.Fatal(err)
				}
			} else {
				bound, err = captureNamedPreparedUpdate(context.Background(), a, owned)
			}
			ok := variant == "exact" || variant == "private child" || variant == "explicit unix scheme"
			if ok {
				if err != nil || len(bound.Replacements) != 1 || !preflight.ValidDigest(bound.SelectionDigest) || bound.Replacements[0].OldID != owned.Resources[0].ID {
					t.Fatal("exact named preview failed to bind evidence", err)
				}
			} else if err == nil || len(bound.Replacements) != 0 {
				t.Fatal("exposed data from an unsuccessful capture", err)
			}
			if variant == "exact" {
				var preview bytes.Buffer
				if err := runNamedPreview(context.Background(), a, &preview); err != nil {
					t.Fatal("checked preview unavailable", err)
				}
				var ordinary preflight.Result
				if err := json.Unmarshal(preview.Bytes(), &ordinary); err != nil || ordinary.SelectionDigest == nil || *ordinary.SelectionDigest != bound.SelectionDigest {
					t.Fatal("prepared capture changed the checked preview digest", err)
				}
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			expectedConnections, expectedEvidence := 1, 0
			if ok || variant == "terminal write fails" {
				expectedEvidence = 1
			}
			if variant == "exact" {
				expectedConnections = 2 // one qualified session per observation
			}
			if variant == "unsafe input" || variant == "force not reviewed" {
				expectedConnections = 0
			}
			if f.writes != 0 || f.connections != expectedConnections || evidenceReads != expectedEvidence {
				t.Fatalf("unexpected execution or connection: writes=%d connections=%d evidence=%d", f.writes, f.connections, evidenceReads)
			}
		})
	}
}
