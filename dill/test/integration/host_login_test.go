//go:build integration

package integration

import (
	"crypto/tls"
	"crypto/x509"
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

// tap is a server on the loopback address that counts the requests which
// carried the password.
type tap struct {
	address string
	saw     atomic.Int32
}

func newTap(t *testing.T, withTLS bool, serve http.HandlerFunc) *tap {
	t.Helper()
	out := &tap{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, password, _ := r.BasicAuth(); strings.Contains(password, pullPassword) {
			out.saw.Add(1)
		}
		serve(w, r)
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	if withTLS {
		server.StartTLS()
		trust(t, server.Certificate())
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	out.address = server.Listener.Addr().String()
	return out
}

// trust has the host trust the test servers' certificate. The engines take any
// from the loopback address: Docker always, Podman as plainPodman sets it.
func trust(t *testing.T, certificate *x509.Certificate) {
	before := remote.DefaultTransport
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	remote.DefaultTransport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(func() { remote.DefaultTransport = before })
}

// signedIn serves only who gives the login itself.
func signedIn(serve http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != "reader" || password != pullPassword {
			unauthorized(w, `Basic realm="private"`)
			return
		}
		serve.ServeHTTP(w, r)
	}
}

func unauthorized(w http.ResponseWriter, challenge string) {
	w.Header().Set("WWW-Authenticate", challenge)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusUnauthorized)
	fmt.Fprint(w, `{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`)
}

// privateRegistry holds one small image behind a password.
func privateRegistry(t *testing.T) (image string, server *tap) {
	t.Helper()
	server = newTap(t, true, signedIn(registry.New(registry.Logger(log.New(io.Discard, "", 0)))))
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
	image = server.address + "/private/app:1"
	ref, err := name.ParseReference(image)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(ref, img, remote.WithTransport(remote.DefaultTransport), remote.WithAuth(&authn.Basic{Username: "reader", Password: pullPassword})); err != nil {
		t.Fatal(err)
	}
	server.saw.Store(0)
	return image, server
}

// plainPodman serves Podman with storage of its own that takes the test
// registries as they are, and asks search for names without a registry.
func plainPodman(t *testing.T, search string) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dill-podman-") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	conf, socket := filepath.Join(dir, "registries.conf"), filepath.Join(dir, "s")
	text := "short-name-mode = \"permissive\"\n"
	if search != "" {
		text += fmt.Sprintf("unqualified-search-registries = [%q]\n", search)
	}
	if err := os.WriteFile(conf, []byte(text+"[[registry]]\nlocation = \"127.0.0.1\"\ninsecure = true\n"), 0o600); err != nil {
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
			// Its storage belongs to the user namespace, and stays mounted there.
			_ = exec.Command("podman", "unshare", "sh", "-c", `umount "$0/root/overlay"; rm -rf "$0"`, dir).Run()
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

// pullWith applies a recipe with the image and the login, and returns
// everything Dill said of it. The image has no program, so the apply never
// succeeds.
func (f *applyFixture) pullWith(image, registry, password string) (said string, pulled bool) {
	f.t.Helper()
	f.recipe(map[string]string{"web": fmt.Sprintf(`image = %q; pullPolicy = "missing"; command = List("/none")`, image)})
	request := host.ApplyRequest{RequestID: fmt.Sprintf("%032x", time.Now().UnixNano()), Request: f.request(), Digest: f.plan(f.request()).Digest}
	if password != "" {
		request.Logins = []host.Login{{Registry: registry, Username: "reader", Password: password}}
	}
	var out strings.Builder
	res, err := f.h.Apply(f.ctx, request, func(e host.Event) {
		fmt.Fprintf(&out, "%+v\n", e)
		pulled = pulled || (e.Kind == host.EventResourceFinished && e.Verb == host.VerbPull)
	})
	fmt.Fprintf(&out, "%+v %v %s", res, err, failureDetail(err))
	if err == nil {
		f.t.Errorf("%s: applied", image)
	}
	if strings.Contains(out.String(), pullPassword) {
		f.t.Errorf("%s: the password was said", image)
	}
	return strings.ReplaceAll(out.String(), pullPassword, "PASSWORD"), pulled
}

// A registry gets no login that it would have the engine send in clear text or
// to another address, and the engine is not asked to pull.
func TestHostApplyKeepsALoginFromAnUnsafeRegistry(t *testing.T) {
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) {
		if o.Engine == host.Podman {
			o.Socket = plainPodman(t, "")
		}
	})
	images := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	var open *tap
	open = newTap(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			if strings.Contains(r.PostFormValue("password"), pullPassword) { // as Docker does
				open.saw.Add(1)
			}
			fmt.Fprint(w, `{"token":"pass","access_token":"pass"}`)
			return
		}
		images.ServeHTTP(w, r)
	})
	plain := newTap(t, false, signedIn(images))
	byToken := newTap(t, true, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer pass" {
			unauthorized(w, fmt.Sprintf(`Bearer realm="http://%s/token",service="test",scope="repository:app:pull"`, open.address))
			return
		}
		images.ServeHTTP(w, r)
	})
	sendsOn := newTap(t, true, signedIn(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/" {
			http.Redirect(w, r, "http://"+open.address+r.URL.Path, http.StatusTemporaryRedirect)
		}
	})))
	for _, c := range []struct {
		registry, leak *tap
		want           string
	}{
		{byToken, open, "its token service uses http"},
		{sendsOn, open, "it sends logins on to another address"},
		{plain, plain, "it has no HTTPS"},
	} {
		said, pulled := f.pullWith(c.registry.address+"/app:1", c.registry.address, pullPassword)
		if want := "The login for " + c.registry.address + " was not sent: " + c.want; pulled || !strings.Contains(said, want) {
			t.Errorf("no %q: %s", want, said)
		}
		if n := c.leak.saw.Swap(0); n > 0 {
			t.Errorf("%s: the password was sent %d times in clear text", c.want, n)
		}
	}
}

// Podman asks its search registries for a name without a registry. A Docker Hub
// login does not go there, also when the name is one of Docker Hub's own.
func TestHostApplyKeepsTheHubLoginFromSearchRegistries(t *testing.T) {
	_, search := privateRegistry(t)
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) {
		if o.Engine != host.Podman {
			t.Skip("Podman's rule")
		}
		o.Socket = plainPodman(t, search.address)
	})
	for _, image := range []string{"docker.io", "index.docker.io", "registry-1.docker.io:1", "private/app:1", "app"} {
		said, pulled := f.pullWith(image, "docker.io", pullPassword)
		if pulled || !strings.Contains(said, "no saved login was used") {
			t.Errorf("%s: %s", image, said)
		}
		if n := search.saw.Swap(0); n > 0 {
			t.Errorf("%s: the search registry was sent the password %d times", image, n)
		}
	}
}

// A real engine pulls from a private registry with the login the request
// carries, shows it to no other registry, and Dill keeps it nowhere.
func TestHostApplyPullsWithALogin(t *testing.T) {
	private, _ := privateRegistry(t)
	other, otherServer := privateRegistry(t)
	f := newApplyFixtureOn(t, func(_ string, o *host.Options) {
		if o.Engine == host.Podman {
			o.Socket = plainPodman(t, "")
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
		{"right", private, pullPassword, "", true},
	} {
		said, pulled := f.pullWith(c.image, server, c.password)
		if pulled != c.pulled || !strings.Contains(said, c.want) {
			t.Errorf("%s: pulled %v: %s", c.name, pulled, said)
		}
	}
	if otherServer.saw.Load() != 0 {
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
