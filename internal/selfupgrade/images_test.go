package selfupgrade

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
)

func upgraded(w *world) {
	w.t.Helper()
	w.start()
	w.runHelper()
	if b := w.settled(); b.config.Image != newRef {
		w.t.Fatal(b.config.Image)
	}
}

func (w *world) logged(part string) (n int) {
	for _, line := range w.logs {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

func TestEarlierImagesAreRemoved(t *testing.T) {
	shorten(t)
	w := newWorld(t)
	w.has(repo+":v0.1.0", repo+":latest")
	upgraded(w)
	want := []string{repo + ":latest", oldRef, newRef}
	if !slices.Equal(w.tags(), want) {
		t.Fatal(w.tags())
	}
	if w.logged("removed 2 earlier images, which freed 100 MB") != 1 {
		t.Fatal(w.logs)
	}
}

func TestImagesThatStay(t *testing.T) {
	shorten(t)
	w := newWorld(t)
	w.images = w.images[1:] // without the one that goes
	stays := []string{
		repo + ":v1.0.1", repo + ":v2.0.0", repo + ":latest", repo + ":v0.9.0-rc1", repo + ":0.9.0", repo + ":v0.9",
		repo + ":v0.8.0@sha256:" + strings.Repeat("a", 64), repo + "@sha256:" + strings.Repeat("b", 64),
		"<none>:<none>", "brine:v0.9.0", "localhost/brine:v0.9.0", "registry.test:5000/other:v0.9.0",
		"registry.test:5000/brine/more:v0.9.0", "elsewhere.test/brine:v0.9.0",
	}
	for _, ref := range stays {
		w.has(ref)
	}
	// A stopped container keeps its image, under every name.
	w.has(repo+":v0.5.0", repo+":v0.6.0")
	w.add("someone", container.Config{Image: repo + ":v0.5.0"}, container.HostConfig{})
	before := w.tags()
	w.start()
	w.runHelper()
	if !slices.Equal(w.tags(), before) || w.logged("removed") != 0 {
		t.Fatal(w.tags(), w.logs)
	}
}

func TestEarlierImagesOfAnyName(t *testing.T) {
	for name, c := range map[string]struct {
		before, image, listed string
	}{
		"short":        {"brine:v1.0.0", "brine:v1.1.0", "brine:v0.9.0"},
		"Docker Hub":   {"docker.io/someone/brine:v1.0.0", "someone/brine:v1.1.0", "someone/brine:v0.9.0"},
		"Podman's own": {"localhost/brine:v1.0.0", "localhost/brine:v1.1.0", "localhost/brine:v0.9.0"},
	} {
		t.Run(name, func(t *testing.T) {
			w := &world{t: t}
			w.has(c.listed)
			tidy(t.Context(), w, &journal{Image: c.image}, c.before, w.logf)
			if len(w.images) != 0 {
				t.Fatal(w.tags(), w.logs)
			}
		})
	}
}

// Without a release before, there is nothing to count from.
func TestNothingEarlierThanAnUnknownVersion(t *testing.T) {
	for _, before := range []string{repo + ":latest", repo, oldRef + "@sha256:" + strings.Repeat("a", 64), "other:v1.0.0"} {
		w := &world{t: t}
		w.has(repo + ":v0.9.0")
		tidy(t.Context(), w, &journal{Image: newRef}, before, w.logf)
		if len(w.images) != 1 {
			t.Fatal(before)
		}
	}
}

func TestATidyUpThatFailsIsNotTheUpgrades(t *testing.T) {
	shorten(t)
	w := newWorld(t)
	w.listError = errors.New("no list")
	upgraded(w)
	if len(w.images) != 3 || w.logged("no list") != 1 {
		t.Fatal(w.tags(), w.logs)
	}

	w = newWorld(t)
	w.has(repo + ":v0.1.0")
	w.keeps = repo + ":v0.1.0"
	upgraded(w)
	if !slices.Equal(w.tags(), []string{w.keeps, oldRef, newRef}) || w.logged("could not be removed") != 1 || w.logged("removed 1 earlier") != 1 {
		t.Fatal(w.tags(), w.logs)
	}
	if d := w.boxes[0].agent.Describe(t.Context()); d.Failure != 0 {
		t.Fatal(d)
	}
	if j, err := readJournal(w.dir); j != nil || err != nil {
		t.Fatal(j, err)
	}
}
