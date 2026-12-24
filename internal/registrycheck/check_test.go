package registrycheck

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

type fixture struct {
	host string
	mu   sync.Mutex
	// reads are the manifest requests by method.
	reads  map[string]int
	status int
}

func newRegistry(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{reads: map[string]int{}}
	inner := registry.New()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if strings.Contains(r.URL.Path, "/manifests/") {
			f.reads[r.Method]++
		}
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			http.Error(w, "secret-from-registry", status)
			return
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	f.host = strings.TrimPrefix(s.URL, "http://")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	return f
}

func image(t *testing.T) v1.Image {
	t.Helper()
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func digest(t *testing.T, x interface{ Digest() (v1.Hash, error) }) string {
	t.Helper()
	d, err := x.Digest()
	if err != nil {
		t.Fatal(err)
	}
	return d.String()
}

func index(amd, arm v1.Image) v1.ImageIndex {
	return mutate.AppendManifests(empty.Index,
		mutate.IndexAddendum{Add: amd, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "amd64"}}},
		mutate.IndexAddendum{Add: arm, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: "linux", Architecture: "arm64", Variant: "v8"}}})
}

func (f *fixture) push(t *testing.T, tag string, x remote.Taggable) {
	t.Helper()
	ref, err := name.ParseReference(tag)
	if err != nil {
		t.Fatal(err)
	}
	switch v := x.(type) {
	case v1.ImageIndex:
		err = remote.WriteIndex(ref, v)
	case v1.Image:
		err = remote.Write(ref, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) reset() {
	f.mu.Lock()
	f.reads = map[string]int{}
	f.mu.Unlock()
}

func TestSinglePlatform(t *testing.T) {
	f := newRegistry(t)
	ref := f.host + "/app:1"
	old, next := image(t), image(t)
	f.push(t, ref, old)
	local := Local{RepoDigests: []string{f.host + "/app@" + digest(t, old)}, OS: "linux", Architecture: "amd64"}
	f.reset()
	d, err := Head(context.Background(), ref, nil)
	if err != nil || d != digest(t, old) {
		t.Fatal(d, err)
	}
	if ok, err := Current(context.Background(), ref, d, local, nil); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if f.reads["GET"] != 0 || f.reads["HEAD"] != 1 {
		t.Fatalf("an unchanged tag costs one HEAD and no pull: %v", f.reads)
	}
	f.push(t, ref, next)
	d, _ = Head(context.Background(), ref, nil)
	if ok, err := Current(context.Background(), ref, d, local, nil); ok || err != nil {
		t.Fatal(ok, err)
	}
}

func TestMultiPlatform(t *testing.T) {
	f := newRegistry(t)
	ref := f.host + "/app:latest"
	amd, arm := image(t), image(t)
	first := index(amd, arm)
	f.push(t, ref, first)
	// The engine holds the index digest, as Docker does.
	local := Local{RepoDigests: []string{f.host + "/app@" + digest(t, first)}, OS: "linux", Architecture: "amd64"}
	check := func(local Local, want bool) {
		t.Helper()
		d, err := Head(context.Background(), ref, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Current(context.Background(), ref, d, local, nil); got != want || err != nil {
			t.Fatal(got, err)
		}
	}
	check(local, true)
	// Only the other platform was rebuilt.
	f.push(t, ref, index(amd, image(t)))
	check(local, true)
	// An engine that holds the platform's own digest.
	platform := local
	platform.RepoDigests = []string{f.host + "/app@" + digest(t, amd)}
	check(platform, true)
	f.push(t, ref, index(image(t), arm))
	check(local, false)
	check(platform, false)
	local.Architecture = "s390x"
	d, _ := Head(context.Background(), ref, nil)
	if _, err := Current(context.Background(), ref, d, local, nil); !errors.Is(err, ErrNoPlatform) {
		t.Fatal(err)
	}
}

func TestCannotTell(t *testing.T) {
	f := newRegistry(t)
	ctx := context.Background()
	if _, err := Head(ctx, f.host+"/app@sha256:"+strings.Repeat("a", 64), nil); !errors.Is(err, ErrPinned) {
		t.Fatal(err)
	}
	if _, err := Current(ctx, f.host+"/app:1", "sha256:x", Local{}, nil); !errors.Is(err, ErrLocal) {
		t.Fatal(err)
	}
	if _, err := Current(ctx, f.host+"/app:1", "sha256:x", Local{RepoDigests: []string{"other@sha256:" + strings.Repeat("a", 64)}}, nil); !errors.Is(err, ErrLocal) {
		t.Fatal(err)
	}
	for status, want := range map[int]error{401: ErrLogin, 403: ErrLogin, 404: ErrNotFound, 429: ErrRateLimit, 500: ErrNoAnswer} {
		f.status = status
		if _, err := Head(ctx, f.host+"/app:1", nil); err != want {
			t.Fatal(status, err)
		}
	}
	if _, err := Head(ctx, "127.0.0.1:1/app:1", nil); !errors.Is(err, ErrNoAnswer) {
		t.Fatal(err)
	}
}

func TestDockerHubNames(t *testing.T) {
	for _, ref := range []string{"nginx", "docker.io/library/nginx:latest"} {
		_, tag, err := parse(ref)
		if err != nil || tag.Name() != "index.docker.io/library/nginx:latest" {
			t.Fatal(tag, err)
		}
	}
	held := Held("nginx:alpine", Local{RepoDigests: []string{"docker.io/library/nginx@sha256:" + strings.Repeat("a", 64)}})
	if len(held) != 1 {
		t.Fatal(held)
	}
}

func TestTagsAreReadByPageUpToABound(t *testing.T) {
	for _, pages := range []int{1, 3, tagPages, tagPages + 1} {
		t.Run(strconv.Itoa(pages), func(t *testing.T) {
			asked := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/tags/list") {
					return
				}
				asked++
				if asked < pages {
					w.Header().Set("Link", `</v2/app/tags/list?page=`+strconv.Itoa(asked)+`>; rel="next"`)
				}
				_, _ = fmt.Fprintf(w, `{"name":"app","tags":["%d"]}`, asked)
			}))
			t.Cleanup(server.Close)
			t.Setenv("DOCKER_CONFIG", t.TempDir())
			tags, err := Tags(context.Background(), strings.TrimPrefix(server.URL, "http://")+"/app:1", nil)
			if pages > tagPages {
				if !errors.Is(err, ErrTooMany) || tags != nil || asked > tagPages+1 {
					t.Fatal(len(tags), asked, err)
				}
			} else if err != nil || len(tags) != pages || asked != pages {
				t.Fatal(tags, asked, err)
			}
		})
	}
}

func TestTagsKeepNoRegistryText(t *testing.T) {
	f := newRegistry(t)
	for status, want := range map[int]error{401: ErrLogin, 404: ErrNotFound, 429: ErrRateLimit, 500: ErrNoAnswer} {
		f.status = status
		if _, err := Tags(context.Background(), f.host+"/app:1", nil); err != want {
			t.Fatal(status, err)
		}
	}
}

func TestMadeIsTheImagesDateForThePlatform(t *testing.T) {
	f := newRegistry(t)
	made := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	dated := func(at time.Time) v1.Image {
		img, err := mutate.CreatedAt(image(t), v1.Time{Time: at})
		if err != nil {
			t.Fatal(err)
		}
		return img
	}
	ref, err := name.ParseReference(f.host + "/app:1")
	if err != nil {
		t.Fatal(err)
	}
	platform := func(os, arch string, img v1.Image) mutate.IndexAddendum {
		return mutate.IndexAddendum{Add: img, Descriptor: v1.Descriptor{Platform: &v1.Platform{OS: os, Architecture: arch}}}
	}
	index := mutate.AppendManifests(empty.Index, platform("linux", "arm64", dated(made)), platform("linux", "amd64", dated(made.Add(time.Hour))))
	single := dated(made)
	local := Local{OS: "linux", Architecture: "arm64"}
	for _, write := range []func() (v1.Hash, error){
		func() (v1.Hash, error) {
			h, err := index.Digest()
			return h, errors.Join(err, remote.WriteIndex(ref, index))
		},
		func() (v1.Hash, error) {
			h, err := single.Digest()
			return h, errors.Join(err, remote.Write(ref, single))
		},
	} {
		digest, err := write()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Made(context.Background(), ref.String(), digest.String(), local, nil); err != nil || !got.Equal(made) {
			t.Fatal(got, err)
		}
	}
}
