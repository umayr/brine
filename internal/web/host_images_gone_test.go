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
	page := r.page("/stacks/local/web")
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

// The saved data list names each image as the stack deployed it, else as the
// host tags it, and shows the ID alone where neither does. The tags Dill keeps
// an image by are not names of it.
func TestSavedDataNamesItsImage(t *testing.T) {
	t.Parallel()
	const held = "localhost/dill-snapshot/0123456789abcdef/fedcba9876543210:00112233445566778899aabbccddeeff"
	for _, target := range bothTargets {
		t.Run(target, func(t *testing.T) {
			for name, c := range map[string]struct {
				image, want string
				tags        []string
			}{
				"deployed as":         {image: "sha256:new", tags: []string{"other:9", held}, want: webImage},
				"tagged on the host":  {image: "sha256:old", tags: []string{held, "registry.example.com/web:1"}, want: "registry.example.com/web:1"},
				"kept by Dill's tags": {image: "sha256:old", tags: []string{held, "localhost/dill-kept/s/w:1-old"}},
				"no tag":              {image: "sha256:old"},
			} {
				t.Run(name, func(t *testing.T) {
					r := dataRig(t, target)
					r.host.Saved[0].ImageId = c.image
					r.host.EngineImages, r.host.EngineTags = []string{c.image}, map[string][]string{c.image: c.tags}
					page := r.savedPage()
					want := ""
					if c.want != "" {
						want = `data-snapshot-image>` + c.want + `</span>`
					}
					if !strings.Contains(page, want) || (c.want == "") == strings.Contains(page, "data-snapshot-image>") ||
						!strings.Contains(page, `title="`+c.image+`">`+shortImage(c.image)+`<`) || strings.Contains(page, "dill-") {
						t.Fatalf("list lacks %q: %s", want, page)
					}
				})
			}
		})
	}
}
