//go:build integration

package integration

import (
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/umayr/brine/dill/host"
)

const pullPassword = "recognisable-7c21-password"

// privateRegistry holds one small image behind a password, and counts the
// requests that carried a login.
func privateRegistry(t *testing.T) (image string, logins *atomic.Int32) {
	t.Helper()
	logins = &atomic.Int32{}
	images := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		// Podman answers a challenge with an empty login where it has none.
		if user+password != "" {
			logins.Add(1)
		}
		if user != "reader" || password != pullPassword {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
			return
		}
		images.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	img, err := random.Image(64, 1)
	if err != nil {
		t.Fatal(err)
	}
	config, err := img.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config.OS, config.Architecture = "linux", runtime.GOARCH
	if img, err = mutate.ConfigFile(img, config); err != nil {
		t.Fatal(err)
	}
	image = strings.TrimPrefix(server.URL, "http://") + "/private/app:1"
	ref, err := name.ParseReference(image)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithAuth(&authn.Basic{Username: "reader", Password: pullPassword})); err != nil {
		t.Fatal(err)
	}
	logins.Store(0)
	return image, logins
}

// plainPodman serves Podman with storage of its own that may speak HTTP to the
// test's registries. Docker does that on the loopback address already.
func plainPodman(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dill-podman-") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	conf, socket := filepath.Join(dir, "registries.conf"), filepath.Join(dir, "s")
	if err := os.WriteFile(conf, []byte("[[registry]]\nlocation = \"127.0.0.1\"\ninsecure = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("podman", "--root", filepath.Join(dir, "root"), "--runroot", filepath.Join(dir, "run"), "system", "service", "--time", "0", "unix://"+socket)
	cmd.Env = append(os.Environ(), "CONTAINERS_REGISTRIES_CONF="+conf)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		if os.RemoveAll(dir) != nil {
			_ = exec.Command("podman", "unshare", "rm", "-rf", dir).Run()
		}
	})
	for range 100 {
		if _, err := os.Stat(socket); err == nil {
			return "unix://" + socket
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("podman did not serve")
	return ""
}

// A real engine pulls from a private registry with the login the request
// carries, shows it to no other registry, and Dill keeps it nowhere.
func TestHostApplyPullsWithALogin(t *testing.T) {
	private, _ := privateRegistry(t)
	other, otherLogins := privateRegistry(t)
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) {
		if o.Engine == host.Podman {
			o.Socket = plainPodman(t)
		}
	})
	if f.env == "docker" {
		t.Cleanup(func() { _, _ = runEngineRaw(t, f.env, "rmi", private) })
	}
	server := strings.TrimSuffix(private, "/private/app:1")
	for _, c := range []struct {
		name     string
		image    string
		password string
		want     string
		pulled   bool
	}{
		{"none", private, "", server + " refused it, and no saved login was used", false},
		{"wrong", private, "not-" + pullPassword, "with the saved login for " + server + ": the registry refused it", false},
		{"for another registry", other, pullPassword, "refused it, and no saved login was used", false},
		// The image has no program, so its container does not start.
		{"right", private, pullPassword, "", true},
	} {
		f.recipe(map[string]string{"web": fmt.Sprintf(`image = %q; pullPolicy = "missing"; command = List("/none")`, c.image)})
		request := host.ApplyRequest{RequestID: fmt.Sprintf("%032x", time.Now().UnixNano()), Request: f.request(), Digest: f.plan(f.request()).Digest}
		if c.password != "" {
			request.Logins = []host.Login{{Registry: server, Username: "reader", Password: c.password}}
		}
		var said strings.Builder
		pulled := false
		res, err := f.h.Apply(f.ctx, request, func(e host.Event) {
			fmt.Fprintf(&said, "%+v\n", e)
			pulled = pulled || (e.Kind == host.EventResourceFinished && e.Verb == host.VerbPull)
		})
		fmt.Fprintf(&said, "%+v %v %s", res, err, failureDetail(err))
		if pulled != c.pulled || err == nil || !strings.Contains(said.String(), c.want) {
			t.Errorf("%s: pulled %v: %s", c.name, pulled, strings.ReplaceAll(said.String(), pullPassword, "PASSWORD"))
		}
		if strings.Contains(said.String(), pullPassword) {
			t.Errorf("%s: the password was said", c.name)
		}
	}
	if otherLogins.Load() != 0 {
		t.Error("another registry was shown a login")
	}
	files := 0
	err := filepath.WalkDir(f.options.StateDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		files++
		data, err := os.ReadFile(path)
		if strings.Contains(string(data), pullPassword) {
			t.Errorf("%s holds the password", path)
		}
		return err
	})
	if err != nil || files == 0 {
		t.Error(files, "files searched:", err)
	}
}
