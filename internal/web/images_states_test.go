package web

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/testutil"
)

type imageListEngine struct {
	engine.Engine
	images       []engine.ImageInfo
	err          error
	containers   []engine.ContainerInfo
	containerErr error
}

func (e imageListEngine) ListContainers(context.Context) ([]engine.ContainerInfo, error) {
	return e.containers, e.containerErr
}

func (e imageListEngine) ListImages(context.Context) ([]engine.ImageInfo, error) {
	return e.images, e.err
}

func TestImageRowsHandlerStates(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		engine imageListEngine
		want   string
	}{
		{"empty", imageListEngine{}, `<h2 class="ui-empty-title">No images</h2>`},
		{"engine error", imageListEngine{err: errors.New("engine <offline>")}, "engine &lt;offline&gt;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(t, Deps{Agent: agent.NewLocalAgent(tc.engine, nil)})
			w := httptest.NewRecorder()
			h.objects.imageRows(w, httptest.NewRequest("GET", "/web/images", nil))
			if w.Code != 200 || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("status %d, body %s; want %q", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestImageInventoryStates(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data any
		want []string
	}{
		{"image-rows", imageRowsData{}, []string{`<h2 class="ui-empty-title">No images</h2>`}},
		{"image-list-error", "engine <offline>", []string{"Images not readable", "engine &lt;offline&gt;", "Retry", `hx-sync="#images-body:replace"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			testutil.OK(t, ts[tc.name].Execute(&out, tc.data))
			for _, want := range tc.want {
				if !strings.Contains(out.String(), want) {
					t.Errorf("missing %q in %s", want, out.String())
				}
			}
		})
	}
}

func TestImageRowsUsedBy(t *testing.T) {
	t.Parallel()
	images := []engine.ImageInfo{
		{ID: "sha256:aaa", Tags: []string{"example/app:1", "example/app:latest"}, Created: time.Unix(0, 0)},
		{ID: "sha256:bbb", Tags: []string{"example/idle:1"}, Created: time.Unix(0, 0)},
		{ID: "sha256:ccc", Created: time.Unix(0, 0)},
	}
	pinned := engine.ContainerInfo{Name: "pinned", Image: "example/idle@sha256:" + strings.Repeat("d", 64)}
	byID := pinned
	byID.ImageID = "sha256:bbb"
	containers := []engine.ContainerInfo{
		{ID: "1", Name: "web-1", Image: "example/app:1", Stack: "shop"},
		{ID: "2", Name: "web-2", Image: "example/app:latest", Stack: "shop"},
		{ID: "3", Name: "scratch", Image: "sha256:ccc"},
	}
	for _, tc := range []struct {
		name       string
		containers []engine.ContainerInfo
		err        error
		want       []string
		notWanted  []string
	}{
		{"matched by tag or ID, stacks deduplicated", containers, nil, []string{">shop<", "scratch", "unused"}, []string{"not known"}},
		{"an image Docker names in short", []engine.ContainerInfo{{Name: "long", Image: "docker.io/example/idle:1"}, {Name: "bare", Image: "example/app"}}, nil, []string{"long", "bare", "unused"}, []string{"not known"}},
		{"an image named by its digest", []engine.ContainerInfo{byID}, nil, []string{"pinned", "unused"}, []string{"not known"}},
		{"a container of an unknown image", append(containers, pinned), nil, []string{">shop<", "use not known"}, []string{"unused"}},
		{"unreadable containers never mean unused", nil, errors.New("down"), []string{"use not known"}, []string{"unused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHandler(t, Deps{Agent: agent.NewLocalAgent(imageListEngine{images: images, containers: tc.containers, containerErr: tc.err}, nil)})
			w := httptest.NewRecorder()
			h.objects.imageRows(w, httptest.NewRequest("GET", "/web/images", nil))
			body := w.Body.String()
			for _, want := range tc.want {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q in %s", want, body)
				}
			}
			for _, unwanted := range tc.notWanted {
				if strings.Contains(body, unwanted) {
					t.Errorf("unexpected %q in %s", unwanted, body)
				}
			}
			if len(tc.containers) >= len(containers) && strings.Contains(body, "shop, shop") {
				t.Errorf("a stack is listed once for each of its containers: %s", body)
			}
		})
	}
}

// The list shows a short name. What it leaves out is in the opened row and in
// the search.
func TestImageRowNamesAreShort(t *testing.T) {
	t.Parallel()
	digest := "sha256:" + strings.Repeat("ab", 32)
	kept := "localhost/dill-kept/0011223344556677/8899aabbccddeeff:1798329114207-" + strings.Repeat("c", 64)
	for _, c := range []struct {
		tags            []string
		repository, tag string
		full            []string
	}{
		{[]string{"example/cli:1.2@" + digest}, "example/cli", "1.2@sha256:abababababab", []string{"example/cli:1.2@" + digest}},
		{[]string{"example/cli@" + digest}, "example/cli", "@sha256:abababababab", []string{"example/cli@" + digest}},
		{[]string{kept}, "old image, kept", "", []string{kept}},
		{[]string{kept, "example/app:2"}, "example/app", "2", nil},
		{[]string{"example/app:2"}, "example/app", "2", nil},
	} {
		r := imageRow{ImageInfo: engine.ImageInfo{Tags: c.tags}}
		if r.Repository() != c.repository || r.Tag() != c.tag || !slices.Equal(r.FullName(), c.full) {
			t.Errorf("%v: %q %q %v", c.tags, r.Repository(), r.Tag(), r.FullName())
		}
		for _, tag := range c.tags {
			if !strings.Contains(r.Search(), strings.ToLower(tag)) {
				t.Errorf("%v: %s is not searched", c.tags, tag)
			}
		}
	}
}

// The chip's images are those nothing is known to use: not one whose use is not
// known, and not what a host said earlier.
func TestImageIsUnusedOnlyWhenKnown(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		host   imageRowsData
		usedBy []string
		unused bool
	}{
		{imageRowsData{}, nil, true},
		{imageRowsData{}, []string{"shop"}, false},
		{imageRowsData{UsedByUnavailable: true}, nil, false},
		{imageRowsData{Stale: true}, nil, false},
	} {
		if got := c.host.Unused(imageRow{UsedBy: c.usedBy}); got != c.unused {
			t.Errorf("%+v used by %v: unused %v", c.host, c.usedBy, got)
		}
	}
}

// Removing is the owner's, so only an owner is led to it.
func TestRemoveUnusedIsOfferedToTheOwnerAlone(t *testing.T) {
	t.Parallel()
	ts, err := parseTemplates()
	testutil.OK(t, err)
	one := []pullHost{{ID: localGroupID}}
	two := []pullHost{{ID: localGroupID, Name: "pantry"}, {ID: "h1", Name: "attic"}}
	for _, c := range []struct {
		role      may
		hosts     []pullHost
		want, not []string
	}{
		{may{}, one, []string{`href="/resources/disk?host=local" hidden>Remove unused<`}, []string{"images-remove-unused"}},
		{may{}, two, []string{">On pantry<", `href="/resources/disk?host=h1">On attic<`}, nil},
		{may{}, two[1:], []string{">Remove unused on attic<"}, nil},
		{may{belowOwner: true}, two, []string{`data-chip="unused"`}, []string{"Remove unused", "images-remove-unused"}},
		{may{belowOwner: true}, one, nil, []string{"Remove unused"}},
	} {
		var out bytes.Buffer
		testutil.OK(t, ts["images/index.html"].Execute(&out, &imageListData{pageData: pageData{may: c.role}, RemoveOn: c.hosts}))
		for _, want := range c.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("role %+v, %d hosts: missing %q", c.role, len(c.hosts), want)
			}
		}
		for _, unwanted := range c.not {
			if strings.Contains(out.String(), unwanted) {
				t.Errorf("role %+v, %d hosts: unexpected %q", c.role, len(c.hosts), unwanted)
			}
		}
	}
}
