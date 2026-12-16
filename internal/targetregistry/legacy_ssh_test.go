package targetregistry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// legacySSHEntry is a synthetic record in the format written by releases that
// supported SSH targets. All values are fake.
const legacySSHEntry = `    {
      "id": "old-ssh",
      "revision": 3,
      "host": "host.example",
      "port": 2222,
      "user": "operator",
      "key_path": "/home/operator/.ssh/id_ed25519",
      "host_public_key": "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFAKEKEYFAKEKEYFAKEKEYFAKEKEYFAKEKEYFAKEKEY0",
      "host_key_sha256": "SHA256:fake",
      "agent_installation_id": "fake",
      "engine_id": "11111111-1111-4111-8111-111111111111",
      "remote_socket": "/run/agent.sock",
      "agent_public_key": "fake",
      "agent_fingerprint": "SHA256:fake",
      "engine_kind": "docker",
      "engine_socket": "unix:///run/docker.sock",
      "daemon_id": "daemon",
      "generation": 1,
      "reveal_key_fingerprint": "SHA256:fake"
    }`

func writeLegacyRegistry(t *testing.T, https ...Record) (*Registry, string) {
	t.Helper()
	r := registry(t)
	d := disk{Version: 2, Targets: https}
	b, err := d.marshal()
	if err != nil {
		t.Fatal(err)
	}
	// Splice the old-format entry in front of any HTTPS records.
	var w wireDisk
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	var legacy json.RawMessage
	if err := json.Unmarshal([]byte(legacySSHEntry), &legacy); err != nil {
		t.Fatal(err)
	}
	w.Targets = append([]json.RawMessage{legacy}, w.Targets...)
	out, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out = append(out, '\n')
	path := filepath.Join(r.dir, "targets.json")
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	return r, path
}

func TestLegacySSHEntryLoadsReadOnlyAndIsNotATarget(t *testing.T) {
	r, _ := writeLegacyRegistry(t)
	ctx := context.Background()
	targets, err := r.ListContext(ctx)
	if err != nil || len(targets) != 0 {
		t.Fatalf("legacy entry became a target: %v %v", targets, err)
	}
	legacy, err := r.ListLegacy(ctx)
	if err != nil || len(legacy) != 1 || legacy[0].ID != "old-ssh" || legacy[0].Host != "host.example" || legacy[0].Port != 2222 {
		t.Fatalf("legacy view: %+v %v", legacy, err)
	}
	if _, err := r.GetContext(ctx, "old-ssh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy entry readable as a target: %v", err)
	}
	if _, lease, err := r.AcquireRead(ctx, "old-ssh"); !errors.Is(err, ErrNotFound) || lease != nil {
		t.Fatalf("legacy entry leasable: %v", err)
	}
	if err := r.ForgetHTTPS(ctx, "old-ssh"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("legacy entry forgettable: %v", err)
	}
}

func TestLegacySSHEntrySurvivesHTTPSMutationsUnchanged(t *testing.T) {
	r, path := writeLegacyRegistry(t)
	ctx := context.Background()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// Reading never rewrites the file.
	if _, err := r.ListContext(ctx); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Fatal("read rewrote the registry")
	}
	// A legacy ID cannot be reused by an HTTPS target.
	clash := syntheticHistoryTarget("old-ssh")
	if err := r.AddContext(ctx, clash, clash); !errors.Is(err, ErrConflict) {
		t.Fatalf("legacy ID reused: %v", err)
	}
	row := syntheticHistoryTarget("paired")
	if err := r.AddContext(ctx, row, row); err != nil {
		t.Fatal(err)
	}
	if err := r.ForgetHTTPS(ctx, "paired"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, []byte(legacySSHEntry)) || !bytes.Equal(before, after) {
		t.Fatalf("legacy entry changed:\n%s", after)
	}
	if legacy, err := r.ListLegacy(ctx); err != nil || len(legacy) != 1 {
		t.Fatal(legacy, err)
	}
}

func TestLegacySSHEntryDoesNotHideHTTPSTargets(t *testing.T) {
	row := syntheticHistoryTarget("paired")
	r, _ := writeLegacyRegistry(t, row)
	got, err := r.GetContext(context.Background(), "paired")
	if err != nil || got != row {
		t.Fatal(got, err)
	}
	if _, lease, err := r.AcquireRead(context.Background(), "paired"); err != nil {
		t.Fatal(err)
	} else {
		lease.Close()
	}
}

func TestLegacyEntryStillFailsClosedWhenMalformed(t *testing.T) {
	for name, entry := range map[string]string{
		"bad id":        `{"id":"bad id","host":"h"}`,
		"no id":         `{"host":"h"}`,
		"unknown key":   `{"id":"old","password":"secret"}`,
		"half https":    `{"id":"old","https_address":"192.168.0.5:9443","host":"h"}`,
		"duplicate key": `{"id":"old","id":"older"}`,
		"id only":       `{"id":"x"}`,
		"host only":     `{"id":"old","host":"h","port":22}`,
		"wrong type":    strings.Replace(strings.TrimSpace(legacySSHEntry), `"port": 2222`, `"port": "2222"`, 1),
		"missing key":   strings.Replace(strings.TrimSpace(legacySSHEntry), `"key_path": "/home/operator/.ssh/id_ed25519",`, ``, 1),
	} {
		t.Run(name, func(t *testing.T) {
			r := registry(t)
			body := "{\n  \"version\": 2,\n  \"targets\": [\n    " + entry + "\n  ]\n}\n"
			if err := os.WriteFile(filepath.Join(r.dir, "targets.json"), []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := r.ListContext(context.Background()); err == nil {
				t.Fatal("accepted malformed legacy entry")
			}
			if err := r.Add(record(), record()); err == nil {
				t.Fatal("overwrote an unreadable registry")
			}
		})
	}
}
