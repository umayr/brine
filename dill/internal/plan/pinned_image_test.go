package plan

import (
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

func TestPinnedImageRepresentationRequiresContentAndDesiredProvenance(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	other := "sha256:" + strings.Repeat("b", 64)
	for _, scenario := range []string{"same", "prefix-normalized", "moved-tag", "missing-local-id", "missing-live-id", "short-id", "missing-hash", "wrong-hash", "different-live-reference", "changed-desired-reference", "changed-config"} {
		t.Run(scenario, func(t *testing.T) {
			svc := &config.Service{Image: "synthetic:original", PullPolicy: "never"}
			hash, err := config.ServiceConfigHash("stack", "app", svc)
			if err != nil {
				t.Fatal(err)
			}
			live := &orchestrator.LiveConfig{Image: id, ImageID: id, SystemLabels: map[string]string{"dill.config-hash": hash}}
			localID := id
			switch scenario {
			case "prefix-normalized":
				live.Image = strings.TrimPrefix(id, "sha256:")
			case "moved-tag":
				localID = other
			case "missing-local-id":
				localID = ""
			case "missing-live-id":
				live.ImageID = ""
			case "short-id":
				live.Image, live.ImageID, localID = "aaaaaaaaaaaa", "aaaaaaaaaaaa", "aaaaaaaaaaaa"
			case "missing-hash":
				delete(live.SystemLabels, "dill.config-hash")
			case "wrong-hash":
				live.SystemLabels["dill.config-hash"] = "wrong"
			case "different-live-reference":
				live.Image = "synthetic:different"
			case "changed-desired-reference":
				svc.Image = "synthetic:alias-same-content"
			case "changed-config":
				svc.User = "1000"
			}
			diffs, err := diffConfigs("app", svc, live, localID, "stack")
			if err != nil {
				t.Fatal(err)
			}
			noop := scenario == "same" || scenario == "prefix-normalized"
			if (len(diffs) == 0) != noop {
				t.Fatalf("diffs=%+v", diffs)
			}
			if scenario == "moved-tag" && (len(diffs) != 1 || diffs[0].Field != "image_id") {
				t.Fatalf("moved content not detected: %+v", diffs)
			}
			if scenario == "changed-desired-reference" {
				foundHash := false
				for _, diff := range diffs {
					if diff.Field == "config_hash" {
						foundHash = true
					}
				}
				if !foundHash {
					t.Fatalf("reference provenance ignored: %+v", diffs)
				}
			}
		})
	}
}

// A recorded image is compared by content alone: the container may have been
// created from the reference or from the ID.
func TestDiffConfigsRecordedImage(t *testing.T) {
	old, current := strings.Repeat("a", 64), strings.Repeat("b", 64)
	svc := &config.Service{Image: "app", PinnedImage: "sha256:" + old}
	for name, test := range map[string]struct {
		image, id string
		want      string
	}{
		"created from the reference": {"app", "sha256:" + old, ""},
		"created from the ID":        {"sha256:" + old, "sha256:" + old, ""},
		"a name of Dill's":           {"localhost/dill-kept/x:1", old, ""},
		"another image":              {"app", "sha256:" + current, "image_id"},
	} {
		diffs, err := diffConfigs("web", svc, &orchestrator.LiveConfig{Image: test.image, ImageID: test.id}, svc.PinnedImage, "stack")
		if err != nil {
			t.Fatal(err)
		}
		var got string
		for _, d := range diffs {
			if strings.HasPrefix(d.Field, "image") {
				got += d.Field
			}
		}
		if got != test.want {
			t.Error(name, diffs)
		}
	}
	// The next plan without the record shows the recipe's reference again.
	diffs, err := diffConfigs("web", &config.Service{Image: "app"}, &orchestrator.LiveConfig{Image: "sha256:" + old, ImageID: "sha256:" + old}, "sha256:"+current, "stack")
	if err != nil || len(diffs) == 0 || diffs[0].Field != "image" {
		t.Fatal(diffs, err)
	}
}
