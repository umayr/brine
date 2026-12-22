package agentcmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/internal/coordination"
	"github.com/umayr/brine/dill/internal/operation"
	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/prepared"
)

func TestPreparedCaptureChildIsBoundedAndCorrelated(t *testing.T) {
	t.Setenv("DILL_CAPTURE_PRIVATE_SENTINEL", "must-not-inherit")
	for _, variant := range []string{"exact", "wrong target", "wrong owner", "wrong stack", "extra output", "oversized", "failed child"} {
		t.Run(variant, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			exe, pkl, path, socket := filepath.Join(dir, "child"), filepath.Join(dir, "pkl"), filepath.Join(dir, "compose.pkl"), filepath.Join(dir, "docker.sock")
			const daemon = "qualified-test-daemon"
			id, err := coordination.DockerIdentity(daemon)
			if err != nil {
				t.Fatal(err)
			}
			oldID, network := strings.Repeat("c", 64), strings.Repeat("d", 64)
			owned := operation.ManagedExpectation{Mode: "update", Resources: []operation.ManagedResource{{Kind: "container", Name: "demo_web", ID: oldID}, {Kind: "network", Name: "demo", ID: network}}}
			expected, err := prepared.EncodeCaptureOwnership(owned)
			if err != nil {
				t.Fatal(err)
			}
			u := prepared.BoundUpdate{Target: preflight.Target{Engine: "docker", EndpointDigest: operation.Digest(socket), QualifiedIdentityDigest: "sha256:" + id}, Stack: "demo", NetworkID: network, InputDigest: operation.Digest("input"), SelectionDigest: operation.Digest("selection"),
				Replacements: []prepared.Replacement{{Service: "web", ContainerName: "demo_web", OldID: oldID, Image: "docker.io/library/alpine@sha256:" + strings.Repeat("a", 64), ImageID: "sha256:" + strings.Repeat("b", 64)}}}
			switch variant {
			case "wrong target":
				u.Target.EndpointDigest = operation.Digest("another socket")
			case "wrong owner":
				u.Replacements[0].OldID = strings.Repeat("e", 64)
			case "wrong stack":
				u.Stack, u.Replacements[0].ContainerName = "other", "other_web"
			}
			body, err := prepared.EncodeCaptureUpdate(u)
			if err != nil {
				t.Fatal(err)
			}
			if variant == "extra output" {
				body = append(body, []byte("{}")...)
			}
			if variant == "oversized" {
				body = append(body, []byte(strings.Repeat("x", prepared.MaxRecordBytes))...)
			}
			script := "#!/bin/sh\nset -eu\n" +
				"test \"$1\" = _prepared-capture; test \"$2\" = up; test \"${3}\" = --contract; test \"$PWD\" = '" + strings.ReplaceAll(dir, "'", "'\\''") + "'\n" +
				"test -z \"${DILL_CAPTURE_PRIVATE_SENTINEL:-}\"; test \"$DILL_PKL_PATH\" = '" + strings.ReplaceAll(pkl, "'", "'\\''") + "'\n" +
				"for last; do :; done; test \"$last\" = never\n" +
				"input=; IFS= read -r input || :; test \"$input\" = '" + string(expected) + "'\n" +
				"printf '%s' '" + string(body) + "'\n"
			if variant == "failed child" {
				script += "exit 1\n"
			}
			if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			got, err := cliPreparedCapture(exe, pkl, socket, daemon, dir, nil)(ctx, path, "demo", owned)
			if variant == "exact" {
				if err != nil || !got.MatchesOwnership(owned) || got.Target != u.Target {
					t.Fatal("exact child evidence not accepted", err)
				}
			} else if !errors.Is(err, prepared.ErrEvidence) || len(got.Replacements) != 0 {
				t.Fatal("untrusted child evidence accepted", err)
			}
		})
	}
}
