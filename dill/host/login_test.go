//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const secretPassword = "recognisable-pässword&7c21"

const privateImages = `amends "../dill.pkl"
engine = "docker"
services {
  ["web"] { image = "ghcr.io/acme/web:" + read("env:VERSION"); restart = "no"; pullPolicy = "always" }
  ["hub"] { image = "busybox:1"; restart = "no"; pullPolicy = "always" }
  ["other"] { image = "ghcr.io.example.com/acme/web:1"; restart = "no"; pullPolicy = "always" }
}
`

func TestLoginRegistry(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ image, docker, podman string }{
		// Podman reads these as short names, and asks its search registries.
		{"docker.io", "docker.io", ""},
		{"docker.io:1", "docker.io", ""},
		{"index.docker.io", "docker.io", ""},
		{"registry-1.docker.io", "docker.io", ""},
		{"nginx", "docker.io", ""},
		{"acme/web:1", "docker.io", ""},
		{"docker.io/library/nginx", "docker.io", "docker.io"},
		{"index.docker.io/library/nginx", "docker.io", "docker.io"},
		{"registry-1.docker.io/library/nginx", "docker.io", "docker.io"},
		{"ghcr.io/acme/web@sha256:" + strings.Repeat("a", 64), "ghcr.io", "ghcr.io"},
		{"ghcr.io:443/acme/web", "ghcr.io:443", "ghcr.io:443"},
		{"localhost/web", "localhost", "localhost"},
		{"192.0.2.1:5000/web", "192.0.2.1:5000", "192.0.2.1:5000"},
		{"not an image", "", ""},
	} {
		if got := host.LoginRegistry(host.Docker, c.image); got != c.docker {
			t.Errorf("Docker, %s: %q", c.image, got)
		}
		if got := host.LoginRegistry(host.Podman, c.image); got != c.podman {
			t.Errorf("Podman, %s: %q", c.image, got)
		}
	}
	// What the engine is given with a login names the registry.
	for image, want := range map[string]string{
		"nginx": "docker.io/library/nginx", "docker.io": "docker.io/library/docker.io", "docker.io/acme/web:1": "docker.io/acme/web:1", "ghcr.io/acme/web": "ghcr.io/acme/web",
	} {
		if _, got := host.LoginReference(host.Docker, image); got != want {
			t.Errorf("%s in full: %q", image, got)
		}
	}
}

// A login reaches the engine for its own registry's images only, and neither
// the state folder, the events nor the answer ever hold it, also when the
// registry's error repeats it or the process ends in the middle.
func TestLoginsStayOutOfEverythingKept(t *testing.T) {
	logins := []host.Login{
		{Registry: "ghcr.io", Username: "reader", Password: secretPassword},
		{Registry: "docker.io", Username: "hubreader", Password: secretPassword},
	}
	for name, c := range map[string]struct {
		says    string // the engine's error for ghcr.io, with the password in it
		crash   bool
		outcome host.Outcome
		want    string
	}{
		"works":        {outcome: host.OutcomeSucceeded},
		"refused":      {says: "unauthorized: %s", outcome: host.OutcomeDeclined, want: "with the saved login for ghcr.io: the registry refused it"},
		"other answer": {says: "strange %s", outcome: host.OutcomeDeclined, want: "what the engine said is left out"},
		"crash":        {crash: true, outcome: host.OutcomeDeclined},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUpRig(t, privateImages, nil)
			newWeb(t, map[string]http.HandlerFunc{"https://ghcr.io": private("", manifest), "https://index.docker.io": private("", manifest)})
			sent := map[string]string{}
			r.engine.pulls = func(image, auth string) string {
				sent[image] = auth
				if c.says != "" && strings.HasPrefix(image, "ghcr.io/") {
					return fmt.Sprintf(c.says, secretPassword+" "+auth)
				}
				return ""
			}
			plan, err := r.plan()
			if err != nil {
				t.Fatal(err, detailOf(err))
			}
			if c.crash {
				host.SetApplyHook(func(point string) {
					if point == "build" {
						panic("crash with " + secretPassword)
					}
				})
				defer host.SetApplyHook(nil)
			}
			var said strings.Builder
			request := host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest, Logins: logins}
			res, err := r.h.Apply(context.Background(), request, func(e host.Event) { fmt.Fprintf(&said, "%+v %+v\n", e, e.Resource) })
			if res.Outcome != c.outcome && !(c.crash && res.Outcome == host.OutcomeUnknown) {
				t.Fatal(res, err, detailOf(err))
			}
			if !strings.Contains(detailOf(err), c.want) {
				t.Error("detail: ", detailOf(err))
			}
			status, statusErr := r.h.Status(context.Background(), request.RequestID)
			fmt.Fprintf(&said, "%+v %v %s %+v %v %+v %#v", res, err, detailOf(err), status, statusErr, request, request)
			encoded, _ := json.Marshal(request)
			said.Write(encoded)
			for image, auth := range sent {
				var got struct{ Username, Password string }
				raw, _ := base64.URLEncoding.DecodeString(auth)
				json.Unmarshal(raw, &got)
				want := map[string]string{"ghcr.io/acme/web": "reader", "docker.io/library/busybox": "hubreader"}[image]
				if got.Username != want || (got.Password == secretPassword) != (want != "") {
					t.Errorf("%s was pulled as %q", image, got.Username)
				}
				if auth != "" && want != "" {
					noSecret(t, "what was said", said.String(), auth)
				}
			}
			if len(sent) == 0 || (name == "works" && len(sent) != 3) {
				t.Fatal("pulled: ", len(sent))
			}
			noSecret(t, "what was said", said.String())
			for _, dir := range []string{r.h.StateDirForTest(), r.root, r.bindRoot} {
				filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
					if err == nil && d.Type().IsRegular() {
						data, _ := os.ReadFile(path)
						noSecret(t, path, string(data))
					}
					return nil
				})
			}
		})
	}
}

func noSecret(t *testing.T, where, text string, also ...string) {
	t.Helper()
	for _, form := range append(also, secretPassword, base64.StdEncoding.EncodeToString([]byte("reader:"+secretPassword)), "hubreader") {
		if strings.Contains(text, form) {
			t.Errorf("%s holds the login", where)
		}
	}
}

func TestRefusedPullWithoutALoginSaysSo(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, privateImages, nil)
	r.engine.pulls = func(image, _ string) string {
		if strings.HasPrefix(image, "ghcr.io/") {
			return "Head \"https://ghcr.io/v2/\": denied: denied"
		}
		return ""
	}
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if _, err = r.apply(plan, 0, ""); !strings.Contains(detailOf(err), "ghcr.io refused it, and no saved login was used") {
		t.Fatal(err, detailOf(err))
	}
}

func TestIncompleteLoginIsRefused(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, privateImages, nil)
	plan, err := r.plan()
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	_, err = r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: r.request(), Digest: plan.Digest, Logins: []host.Login{{Registry: "ghcr.io", Password: secretPassword}}}, nil)
	var refusal *host.Error
	if !errors.As(err, &refusal) || refusal.Reason != host.ReasonInvalidRequest {
		t.Fatal(err)
	}
}
