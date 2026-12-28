package plan

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// Podman reports the name it resolved a short reference to. Only an unchanged
// reference that still names the content that runs is no change.
func TestDiffConfigsResolvedImageName(t *testing.T) {
	running, moved := strings.Repeat("a", 64), strings.Repeat("b", 64)
	digest, other := "@sha256:"+strings.Repeat("d", 64), "@sha256:"+strings.Repeat("e", 64)
	for name, test := range map[string]struct {
		// ref is the recipe the container was created from, and edit what the
		// recipe says now, if it was edited.
		ref, edit string
		change    func(live *orchestrator.LiveConfig, local *string)
		want      string
	}{
		"unchanged":            {ref: "app:1"},
		"another registry":     {ref: "app:1", change: func(l *orchestrator.LiveConfig, _ *string) { l.Image = "registry.example.com/app:1" }},
		"another of its names": {ref: "app:1", change: func(l *orchestrator.LiveConfig, _ *string) { l.Image = "docker.io/library/app:latest" }},
		"digest pin":           {ref: "app" + digest},

		"the tag moved":             {ref: "app:1", change: func(_ *orchestrator.LiveConfig, local *string) { *local = moved }, want: "image_id"},
		"another tag":               {ref: "app:1", edit: "app:2", change: func(_ *orchestrator.LiveConfig, local *string) { *local = moved }, want: "config_hash,image"},
		"another tag, same content": {ref: "app:1", edit: "app:2", want: "config_hash,image"},
		"the name written out":      {ref: "app:1", edit: "docker.io/library/app:1", want: "config_hash"},
		"another digest":            {ref: "app" + digest, edit: "app" + other, want: "config_hash,image"},
		"missing locally":           {ref: "app:1", change: func(_ *orchestrator.LiveConfig, local *string) { *local = "" }, want: "image"},
		"the container's ID unread": {ref: "app:1", change: func(l *orchestrator.LiveConfig, _ *string) { l.ImageID = "" }, want: "image"},
		"neither ID read":           {ref: "app:1", change: func(l *orchestrator.LiveConfig, local *string) { l.ImageID, *local = "", "" }, want: "image"},
		"a short ID":                {ref: "app:1", change: func(l *orchestrator.LiveConfig, local *string) { l.ImageID, *local = "aaaaaaaaaaaa", "aaaaaaaaaaaa" }, want: "image"},
		"no hash":                   {ref: "app:1", change: func(l *orchestrator.LiveConfig, _ *string) { delete(l.SystemLabels, "dill.config-hash") }, want: "image"},
		// Docker reports the reference a container was created with, so another
		// string there is another reference.
		"an engine that reports the reference as written": {ref: "app:1", change: func(l *orchestrator.LiveConfig, _ *string) { l.NameResolved = false }, want: "image"},
	} {
		t.Run(name, func(t *testing.T) {
			svc := &config.Service{Image: test.ref}
			hash, err := config.ServiceConfigHash("stack", "app", svc)
			if err != nil {
				t.Fatal(err)
			}
			// Podman writes image IDs without their algorithm.
			live := &orchestrator.LiveConfig{Image: "docker.io/library/" + test.ref, NameResolved: true, ImageID: running,
				SystemLabels: map[string]string{"dill.config-hash": hash}}
			local := running
			if test.change != nil {
				test.change(live, &local)
			}
			if test.edit != "" {
				svc.Image = test.edit
			}
			diffs, err := diffConfigs("app", svc, live, local, "stack")
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range diffs {
				got = append(got, d.Field)
			}
			if strings.Join(got, ",") != test.want {
				t.Fatalf("diffs=%+v, want %q", diffs, test.want)
			}
		})
	}
}

type unreadableImages struct{ ownershipEngine }

func (*unreadableImages) LocalImageID(context.Context, string, string) (string, error) {
	return "", errors.New("synthetic image store failure")
}

func TestComputeFailsWhenTheImageCannotBeRead(t *testing.T) {
	e := &unreadableImages{ownershipEngine{live: &orchestrator.LiveConfig{SystemLabels: map[string]string{
		"dill.managed": "true", "dill.stack": "stack", "dill.service": "app",
	}}}}
	cfg := &config.DillConfig{Services: map[string]*config.Service{"app": {Image: "app:1"}}}
	p, err := Compute(context.Background(), cfg, e, "stack")
	if p != nil || err == nil || !strings.Contains(err.Error(), "resolving local image") {
		t.Fatalf("plan=%+v err=%v", p, err)
	}
}
