//go:build integration

package integration

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// buildImage builds dockerfile on the engine under test and removes the image
// once the test's stacks are gone.
func buildImage(t *testing.T, engine, image, dockerfile string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0600); err != nil {
		t.Fatal(err)
	}
	build := []string{"build", "-t", image, dir}
	if engine == "podman" {
		// OCI images, Podman's default, cannot carry a HEALTHCHECK.
		build = append([]string{"build", "--format", "docker"}, build[1:]...)
	}
	runEngine(t, engine, build...)
	t.Cleanup(func() { _ = exec.Command(engineBinaryName(engine), "rmi", "-f", image).Run() })
}

// A recipe that asks for nothing the image supplies keeps its container: what
// the engine copied from the image is not a change made outside.
func TestImageDefaultsKeepTheContainer(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	stack := fmt.Sprintf("dilldefaults%d", time.Now().UnixNano())
	image := "localhost/" + stack + ":latest"
	buildImage(t, env.engine, image, `FROM docker.io/library/busybox:1.36
ENV APP_HOME=/srv/app
LABEL org.opencontainers.image.title=app
EXPOSE 8080/tcp 8053/udp
VOLUME /data
VOLUME /run
WORKDIR /srv/app
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=1s CMD true
USER nobody
ENTRYPOINT ["sh", "-c"]
CMD ["trap 'exit 0' TERM; while true; do sleep 1; done"]
`)
	file := filepath.Join(t.TempDir(), "compose.pkl")
	cleanupStack(t, bin, file, stack)
	body := fmt.Sprintf(`amends %q
config { name = %q; engine = %q; services { ["app"] { image = %q } } }
`, filepath.Join(root, "dill.pkl"), stack, env.engine, image)
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	up := func() string {
		runDill(t, true, bin, "-f", file, "--timeout", testTimeout(), "up")
		return runEngine(t, env.engine, "inspect", "--format", "{{.Id}}", stack+"_app")
	}
	first := up()
	if second := up(); second != first {
		t.Fatalf("an unchanged stack was replaced: %s -> %s\n%s", first, second,
			runDill(t, true, bin, "-f", file, "--timeout", testTimeout(), "plan"))
	}
}
