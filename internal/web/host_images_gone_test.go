package web

import (
	"context"
	"strings"
	"testing"
)

// The ways on over unknown data leave out a restore whose image is gone, and
// say so.
func TestUnknownDataOffersNoRestoreWithoutItsImage(t *testing.T) {
	t.Parallel()
	r := foreignUnknown(t, "paired", "web")
	r.host.EngineImages = []string{"sha256:old"} // the safety copy's is sha256:new
	r.plan(nil)
	page := r.page("/stacks/web")
	for _, want := range []string{"data-unknown-retry", "data-unknown-accept", "image of the safety copy is no longer on"} {
		if !strings.Contains(page, want) {
			t.Fatalf("page lacks %q: %s", want, page)
		}
	}
	if strings.Contains(page, "data-unknown-safety") {
		t.Fatalf("page offers the safety copy: %s", page)
	}
}

// A snapshot whose image the host no longer has is not offered for restore, and
// an expired one only while its image is read as there.
func TestSnapshotWithoutItsImageIsNotOffered(t *testing.T) {
	t.Parallel()
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			for _, c := range []struct {
				name, state  string
				images       []string
				offered      bool
				says, silent []string
			}{
				{"there", "saved", []string{"sha256:old"}, true, nil, []string{"data-snapshot-image-gone", "data-snapshot-expired"}},
				{"there without the prefix", "saved", []string{"old"}, true, nil, []string{"data-snapshot-image-gone"}},
				{"gone", "saved", []string{"sha256:new"}, false, []string{"its image is no longer on the host"}, nil},
				{"unread", "saved", nil, true, nil, []string{"data-snapshot-image-gone", "data-snapshot-expired"}},
				{"expired, there", "expired", []string{"sha256:old"}, true, []string{"may not be restorable"}, []string{"data-snapshot-image-gone"}},
				{"expired, gone", "expired", []string{}, false, []string{"its image is no longer on the host"}, nil},
				{"expired, unread", "expired", nil, false, []string{"may not be restorable", "could not read"}, []string{"data-snapshot-image-gone"}},
			} {
				t.Run(c.name, func(t *testing.T) {
					r := dataRig(t, target)
					r.host.Saved[0].State, r.host.EngineImages = c.state, c.images
					page := r.savedPage()
					if got := strings.Contains(page, "data-snapshot-restore"); got != c.offered {
						t.Fatalf("offered = %v: %s", got, page)
					}
					for _, want := range c.says {
						if !strings.Contains(page, want) {
							t.Fatalf("page lacks %q: %s", want, page)
						}
					}
					for _, not := range c.silent {
						if strings.Contains(page, not) {
							t.Fatalf("page says %q: %s", not, page)
						}
					}
					_, images, err := r.handler.Deploys.SavedData(context.Background(), "web")
					if err != nil || (images == nil) != (c.images == nil) || images.Gone("sha256:old") != (c.images != nil && !images.Has("old")) {
						t.Fatalf("API images = %v, %v", images, err)
					}
				})
			}
		})
	}
}
