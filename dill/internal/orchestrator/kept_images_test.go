package orchestrator

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

type taggedEngine struct {
	ImageKeeper
	tags []TaggedImage
}

func (e *taggedEngine) TaggedImages(context.Context) ([]TaggedImage, error) { return e.tags, nil }

func imageID(c string) string { return strings.Repeat(c, 64) }

func TestKeptImagesReadsOnlyDillsTagsOfTheStack(t *testing.T) {
	ref := func(stack, service, id string, at int64) TaggedImage {
		return TaggedImage{Ref: KeptRepository(stack, service) + ":" + KeptTag(time.UnixMilli(at), "sha256:"+imageID(id)), ID: "sha256:" + imageID(id)}
	}
	engine := &taggedEngine{tags: []TaggedImage{
		ref("demo", "web", "a", 100), ref("demo", "db", "b", 300), ref("demo", "web", "c", 200), ref("other", "web", "d", 400),
		{Ref: "busybox:latest", ID: imageID("e")}, {Ref: KeptRepository("demo", "web") + ":latest", ID: imageID("f")},
	}}
	got, err := KeptImages(context.Background(), engine, "demo")
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, k := range got {
		ids = append(ids, k.ID[:1])
	}
	if strings.Join(ids, "") != "bca" || got[1].Repository != KeptRepository("demo", "web") || got[1].At != 200 {
		t.Fatal(got)
	}
	// Names that are no repository names stand as digests.
	if repository := KeptRepository("Media_2", "A.b"); repository != strings.ToLower(repository) {
		t.Fatal(repository)
	}
}

// With a limit of one, going v1, v2, v1, v2 always has the image it is about to
// run and the one it replaces.
func TestTrimKeptAlternating(t *testing.T) {
	var kept []KeptImage
	at := int64(0)
	step := func(replaced, running string) []string {
		at++
		kept = append([]KeptImage{{Ref: replaced + "@" + string(rune('0'+at)), At: at, ID: replaced}}, kept...)
		gone := TrimKept(kept, running, replaced, 1)
		kept = slices.DeleteFunc(kept, func(k KeptImage) bool { return slices.Contains(gone, k.Ref) })
		var ids []string
		for _, k := range kept {
			ids = append(ids, k.ID)
		}
		slices.Sort(ids)
		return ids
	}
	for _, s := range []struct{ replaced, running string }{{"v1", "v2"}, {"v2", "v1"}, {"v1", "v2"}} {
		got := step(s.replaced, s.running)
		if !slices.Contains(got, s.replaced) || len(got) > 2 || s.replaced == "v2" && !slices.Contains(got, "v1") {
			t.Fatal(s, got)
		}
	}
	// A third image pushes out the oldest, not the one it replaces.
	if got := step("v2", "v3"); !slices.Equal(got, []string{"v2"}) {
		t.Fatal(got)
	}
}

func TestTrimKept(t *testing.T) {
	list := func(ids ...string) []KeptImage {
		var out []KeptImage
		for i, id := range ids {
			out = append(out, KeptImage{Ref: id + string(rune('0'+i)), ID: id})
		}
		return out
	}
	for name, test := range map[string]struct {
		kept              []KeptImage
		running, replaced string
		limit             int
		gone              []string
	}{
		"within":                 {list("a", "b"), "r", "a", 2, nil},
		"oldest go":              {list("a", "b", "c"), "r", "a", 1, []string{"b1", "c2"}},
		"older tag of one image": {list("a", "a"), "r", "a", 1, []string{"a1"}},
		"running is not counted": {list("a", "r", "b"), "sha256:r", "a", 2, nil},
		"replaced counts first":  {list("b", "a"), "r", "a", 1, []string{"b0"}},
		"nothing replaced works": {list("a", "b"), "r", "", 1, []string{"b1"}},
	} {
		if got := TrimKept(test.kept, test.running, test.replaced, test.limit); !slices.Equal(got, test.gone) {
			t.Error(name, got, test.gone)
		}
	}
}
