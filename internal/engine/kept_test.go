package engine

import "testing"

func TestRemovesKept(t *testing.T) {
	images := []ImageInfo{
		{FullID: "sha256:aaaa1111", Tags: []string{"app:1", "localhost/dill-kept/s/w:1-aaaa1111"}},
		{FullID: "sha256:bbbb2222", Tags: []string{"app:2"}},
		{FullID: "sha256:cccc3333", Tags: []string{"localhost/dill-snapshot/0123/4567:89ab"}},
		{FullID: "sha256:dddd4444", Tags: []string{"localhost/dill-kept/s/w:1-dddd4444", "localhost/dill-snapshot/0123/4567:cdef"}},
	}
	const back, snapshot, both = "Kept for going back", "Kept for a snapshot", "Kept for going back and for a snapshot"
	for ref, want := range map[string]string{
		"sha256:aaaa1111": back, "aaaa": back, "localhost/dill-kept/s/w:1-aaaa1111": back,
		"cccc": snapshot, "localhost/dill-snapshot/0123/4567:89ab": snapshot, "dddd": both,
		"sha256:bbbb2222": "", "app:1": "", "": "", "sha256:": "",
	} {
		if got := RemovesKept(images, ref); got != want {
			t.Errorf("%q: %q", ref, got)
		}
	}
}
