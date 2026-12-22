package engine

import "testing"

func TestRemovesKept(t *testing.T) {
	images := []ImageInfo{
		{FullID: "sha256:aaaa1111", Tags: []string{"app:1", "localhost/dill-kept/s/w:1-aaaa1111"}},
		{FullID: "sha256:bbbb2222", Tags: []string{"app:2"}},
	}
	for ref, want := range map[string]bool{
		"sha256:aaaa1111": true, "aaaa": true, "localhost/dill-kept/s/w:1-aaaa1111": true,
		"sha256:bbbb2222": false, "app:1": false, "": false, "sha256:": false,
	} {
		if got := RemovesKept(images, ref); got != want {
			t.Errorf("%q: %v", ref, got)
		}
	}
}
