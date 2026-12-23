package config

import (
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/loader"
)

// offlineProject builds a package, serves it from a local HTTPS server, and
// resolves a project that depends on it with that server standing in for the
// package host, which fills cache. It returns the project's recipe, the
// dependency's address and a stop function for the server. The recipe's
// dependency lives at an address that resolves nowhere, so only the cache can
// supply it once the server is gone.
func offlineProject(t *testing.T, pkl, cache string) (recipe string, stop func()) {
	t.Helper()
	// Pkl matches a module to its project by path, so no symlink may be in it.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const host = "packages.invalid"
	write("lib/PklProject", `amends "pkl:Project"
package {
  name = "lib"
  version = "1.0.0"
  baseUri = "package://`+host+`/lib"
  packageZipUrl = "https://`+host+`/lib/lib@1.0.0.zip"
}
`)
	write("lib/flags.pkl", `image = "busybox"`)
	run := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command(pkl, args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pkl %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	run(filepath.Join(root, "lib"), "project", "package", "--skip-publish-check", "--output-path", filepath.Join(root, "served", "%{name}@%{version}"))

	served := filepath.Join(root, "served", "lib@1.0.0")
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(served, filepath.Base(r.URL.Path)))
	}))
	certificate := filepath.Join(root, "server.pem")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(certificate, block, 0o644); err != nil {
		t.Fatal(err)
	}
	target, _ := url.Parse(server.URL)
	rewrite := "https://" + host + "/=https://" + target.Host + "/"

	write("app/PklProject", `amends "pkl:Project"
dependencies { ["lib"] { uri = "package://`+host+`/lib@1.0.0" } }
`)
	write("app/compose.pkl", `import "@lib/flags.pkl"
output { renderer = new JsonRenderer {} }
config = new Dynamic {
  name = "app"
  engine = "docker"
  services = new Mapping { ["web"] = new Dynamic { image = flags.image } }
}
`)
	run(filepath.Join(root, "app"), "project", "resolve", "--cache-dir", cache, "--ca-certificates", certificate, "--http-rewrite", rewrite)
	// Evaluating once while the host is up is what fills the cache.
	run(filepath.Join(root, "app"), "eval", "--cache-dir", cache, "--ca-certificates", certificate, "--http-rewrite", rewrite, "compose.pkl")
	return filepath.Join(root, "app", "compose.pkl"), server.Close
}

// A project with PklProject dependencies evaluates from Pkl's package cache
// when the package host cannot be reached, as the host library evaluates it,
// and does not with an empty cache. The CLI uses Pkl's default cache, under
// the user's home folder, which no environment variable moves, so it is not
// exercised here.
func TestPackagesFromCacheOffline(t *testing.T) {
	pkl, err := loader.FindPkl(context.Background())
	if err != nil {
		t.Skip("no pkl:", err)
	}
	cache := filepath.Join(t.TempDir(), "cache")
	recipe, stop := offlineProject(t, pkl, cache)
	stop() // the package host is unreachable from here on
	root := filepath.Dir(filepath.Dir(recipe))

	load := func(cacheDir string) (*DillConfig, error) {
		ctx := WithConfinedEvaluation(context.Background(), &Confined{Pkl: pkl, CacheDir: cacheDir, Root: root, Variables: map[string]string{}})
		return Load(ctx, recipe)
	}
	cfg, err := load(cache)
	if err != nil || cfg.Services["web"].Image != "busybox" {
		t.Fatal("from the cache:", err)
	}
	if _, err := load(filepath.Join(t.TempDir(), "empty")); err == nil {
		t.Fatal("evaluated without a cache or a package host")
	}

	// The check that may not use the network still loads what is cached: as a
	// project's dependency, and by the package's own address, as a stack
	// amends the published schema.
	direct := filepath.Join(t.TempDir(), "direct.pkl")
	if err := os.WriteFile(direct, []byte(`import "package://packages.invalid/lib@1.0.0#/flags.pkl"
output { renderer = new JsonRenderer {} }
config = new Dynamic {
  name = "app"
  engine = "docker"
  services = new Mapping { ["web"] = new Dynamic { image = flags.image } }
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{recipe, direct} {
		dir, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		if path == recipe {
			dir = filepath.Dir(dir)
		}
		ctx := WithConfinedEvaluation(context.Background(), &Confined{Pkl: pkl, CacheDir: cache, Root: dir, Variables: map[string]string{}, NoNetwork: true})
		if cfg, err := Load(ctx, filepath.Join(filepath.Dir(path), filepath.Base(path))); err != nil || cfg.Services["web"].Image != "busybox" {
			t.Fatalf("%s from the cache without the network: %v", filepath.Base(path), err)
		}
	}
}
