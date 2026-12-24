//go:build integration

package integration

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// fillFiles makes what a stack's data can hold, as another user than root. The
// last line swaps a folder for a link and back until the container ends.
const fillFiles = `cd /data
mkdir -p a/deep; echo one > a/one; ln -s one a/near; ln -s ../../../../etc/passwd out; ln -s /etc absolute
mkfifo pipe; echo odd > "$(printf 'odd\nname')"; echo raw > "$(printf 'raw\377name')"
dd if=/dev/zero of=holes bs=1 count=0 seek=300000000 2>/dev/null; mknod device c 1 3 2>/dev/null || true
echo private > private; chown 999:999 private; chmod 600 private
mkdir real; echo inside > real/hostname; ln -s /etc link; echo of-the-folder > /folder/file
trap 'exit 0' TERM; echo ready > /folder/ready
while true; do mv real swapped; mv swapped real; mv link swapped; mv swapped link; done`

// A volume and a data folder of a running stack are listed and read through a
// helper container, which follows no link and is gone afterwards.
func TestHostFiles(t *testing.T) {
	env := integrationEnv(t)
	socket := hostSocket(env.engine)
	if !strings.HasPrefix(socket, "unix:///") {
		t.Skip("set DILL_ENGINE_SOCKET to a unix socket")
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Fatal("pinned Pkl required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	stack := fmt.Sprintf("dill-it-files-%d", time.Now().UnixNano())
	image := "localhost/" + stack + ":latest"
	files := t.TempDir()
	build := exec.Command("go", "build", "-tags", "containers_image_openpgp,exclude_graphdriver_devicemapper,exclude_graphdriver_btrfs", "-o", filepath.Join(files, "dill"), "./cmd/dill")
	build.Dir, build.Env = repoRoot(t), append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building dill: %v\n%s", err, out)
	}
	if err := os.WriteFile(filepath.Join(files, "Dockerfile"), []byte("FROM docker.io/library/busybox:1.36\nCOPY dill /bin/dill\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runEngine(t, env.engine, "build", "-t", image, files)
	t.Cleanup(func() { _, _ = runEngineRaw(t, env.engine, "rmi", "-f", image) })

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, bind, state := filepath.Join(base, "project"), filepath.Join(base, "bind"), filepath.Join(base, "state")
	schema, err := os.ReadFile(filepath.Join(repoRoot(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	recipe := `amends "dill.pkl"
config { engine = "` + env.engine + `"; services { ["app"] {
  image = "docker.io/library/busybox:1.36"; pullPolicy = "missing"; stopGracePeriod = 1.s
  command = List("sh", "-c", ` + "#\"\"\"\n" + fillFiles + "\n\"\"\"#" + `)
  mounts { new VolumeMount { volume = "data"; target = "/data" }; new BindMount { source = "./folder"; target = "/folder" }; new BindMount { source = "/etc"; target = "/host-etc"; readOnly = true } }
} } volumes { ["data"] {} } }
`
	if err := errors.Join(os.Mkdir(root, 0o755), os.MkdirAll(filepath.Join(bind, "folder"), 0o777), os.Chmod(filepath.Join(bind, "folder"), 0o777), os.Mkdir(state, 0o700),
		os.WriteFile(filepath.Join(root, "dill.pkl"), schema, 0o644), os.WriteFile(filepath.Join(root, "main.pkl"), []byte(recipe), 0o644)); err != nil {
		t.Fatal(err)
	}
	options := host.Options{Engine: host.EngineKind(env.engine), Socket: socket, StateDir: state, SecretsDir: "/run/dill/secrets",
		PklPath: pkl, PklCacheDir: t.TempDir(), MoveImage: func(context.Context) (string, error) { return image, nil }}
	h, err := host.Open(ctx, options)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	forgetMarker(t, env.engine, state)
	defer h.Close()
	volume, container := stack+"_data", stack+"_app"
	t.Cleanup(func() {
		_, _ = runEngineRaw(t, env.engine, "rm", "-f", container)
		_, _ = runEngineRaw(t, env.engine, "run", "--rm", "-v", bind+":/data", image, "find", "/data", "-mindepth", "1", "-delete")
		_, _ = runEngineRaw(t, env.engine, "volume", "rm", volume)
		_, _ = runEngineRaw(t, env.engine, "network", "rm", stack)
	})
	request := host.Request{Action: host.Up, Stack: stack, Recipe: &host.Recipe{Root: root, Entrypoint: "main.pkl", BindRoot: bind}}
	plan, err := h.Plan(ctx, request)
	if err != nil {
		t.Fatal(err, failureDetail(err))
	}
	if done, err := h.Apply(ctx, host.ApplyRequest{RequestID: strings.Repeat("ab", 16), Request: request, Digest: plan.Digest}, func(host.Event) {}); err != nil || done.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), done)
	}
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(bind, "folder", "ready")); err == nil {
			break
		}
		if time.Since(start) > time.Minute {
			t.Fatal("the stack's data was not made:", runEngineOrEmpty(engineBinaryName(env.engine), "logs", container))
		}
	}

	ref := func(kind host.ResourceKind, name, path string) host.FileRef {
		return host.FileRef{Stack: stack, BindRoot: bind, Kind: kind, Name: name, Path: path}
	}
	read := func(ref host.FileRef, limit uint64) (string, host.FileEntry, error) {
		var out bytes.Buffer
		var e host.FileEntry
		err := h.ReadFile(ctx, ref, limit, func(got host.FileEntry) error { e = got; return nil }, &out)
		return out.String(), e, err
	}
	reason := func(err error) host.Reason {
		var failure *host.Error
		if errors.As(err, &failure) {
			return failure.Reason
		}
		return ""
	}

	places, err := h.FilePlaces(ctx, stack, bind)
	if err != nil || len(places) != 2 || places[0].Name != volume || places[0].Closed != "" || places[1].Name != "folder" || places[1].Closed != "" {
		t.Fatalf("%+v %v %s", places, err, failureDetail(err))
	}
	entries, more, err := h.ListFiles(ctx, ref(host.Volume, volume, ""))
	if err != nil || more {
		t.Fatal(err, failureDetail(err))
	}
	kinds := map[string]string{}
	for _, e := range entries {
		kinds[e.Name] = e.Kind + " " + e.Target
	}
	for name, want := range map[string]string{"a": "folder ", "out": "link ../../../../etc/passwd", "absolute": "link /etc", "pipe": "pipe ", "odd\nname": "file ", "raw\xffname": "file ", "holes": "file ", "private": "file "} {
		if kinds[name] != want {
			t.Errorf("%q is %q, want %q", name, kinds[name], want)
		}
	}
	for path, want := range map[string]string{"a/one": "one\n", "odd\nname": "odd\n", "raw\xffname": "raw\n", "private": "private\n"} {
		if got, _, err := read(ref(host.Volume, volume, path), 100); err != nil || got != want {
			t.Errorf("%q: %q %v %s", path, got, err, failureDetail(err))
		}
	}
	if got, _, err := read(ref(host.Folder, "folder", "file"), 100); err != nil || got != "of-the-folder\n" {
		t.Errorf("a file of the folder: %q %v %s", got, err, failureDetail(err))
	}
	for path, want := range map[string]host.Reason{"out": host.ReasonFileRefused, "absolute/hostname": host.ReasonFileRefused, "a/near": host.ReasonFileRefused, "pipe": host.ReasonFileRefused,
		"holes": host.ReasonFileRefused, "gone": host.ReasonNotFound, "../../etc/passwd": host.ReasonInvalidRequest} {
		if got, _, err := read(ref(host.Volume, volume, path), 100); reason(err) != want || got != "" {
			t.Errorf("%q: %q %v %s", path, got, err, failureDetail(err))
		}
	}
	if _, ok := kinds["device"]; ok {
		if _, _, err := read(ref(host.Volume, volume, "device"), 100); reason(err) != host.ReasonFileRefused {
			t.Errorf("a device: %v %s", err, failureDetail(err))
		}
	}
	// 300 MB of holes go through whole.
	var size countingWriter
	if err := h.ReadFile(ctx, ref(host.Volume, volume, "holes"), 1<<30, func(host.FileEntry) error { return nil }, &size); err != nil || size != 300000000 {
		t.Error("a file with holes:", size, err, failureDetail(err))
	}
	archive, e, err := read(ref(host.Volume, volume, "a"), 1<<20)
	if err != nil || e.Kind != host.FileKindFolder {
		t.Fatal(err, failureDetail(err))
	}
	var names []string
	for in := tar.NewReader(strings.NewReader(archive)); ; {
		header, err := in.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, header.Name+header.Linkname)
	}
	if slices.Sort(names); !slices.Equal(names, []string{"a/", "a/deep/", "a/nearone", "a/one"}) {
		t.Errorf("%q", names)
	}
	if _, _, err := read(ref(host.Volume, volume, ""), 1<<20); reason(err) != host.ReasonFileRefused {
		t.Errorf("a folder over the limit: %v %s", err, failureDetail(err))
	}
	// The container swaps the folder for a link to its /etc all the while.
	inside := 0
	for range 30 {
		got, _, err := read(ref(host.Volume, volume, "swapped/hostname"), 1000)
		switch {
		case err == nil && got == "inside\n":
			inside++
		case err == nil || reason(err) != host.ReasonFileRefused && reason(err) != host.ReasonNotFound:
			t.Fatalf("%q %v %s", got, err, failureDetail(err))
		}
	}
	t.Log("the swapped folder was read as itself", inside, "times of 30")

	// What the helper is, seen while its reader waits, and a leftover of its name.
	helper := orchestrator.MoveMarkName(stack) + "-helper"
	runEngine(t, env.engine, "run", "-d", "--name", helper, "--label", orchestrator.MoveHelperLabel+"="+stack, "docker.io/library/busybox:1.36", "sleep", "600")
	if err := h.ReadFile(ctx, ref(host.Volume, volume, "holes"), 1<<30, func(host.FileEntry) error {
		got := runEngine(t, env.engine, "inspect", "--format", "{{.HostConfig.NetworkMode}} {{.HostConfig.ReadonlyRootfs}} {{.HostConfig.Privileged}} {{.HostConfig.Memory}} {{.HostConfig.PidsLimit}} {{len .Mounts}} {{range .Mounts}}{{.Destination}} {{.RW}}{{end}}", helper)
		if got != "none true false 268435456 64 1 /data false" {
			t.Error("the helper is", got)
		}
		return nil
	}, io.Discard); err != nil {
		t.Error("beside a leftover:", err, failureDetail(err))
	}
	if left := runEngineOrEmpty(engineBinaryName(env.engine), "ps", "-aq", "--filter", "label="+orchestrator.MoveHelperLabel+"="+stack); left != "" {
		t.Error("a helper is left:", left)
	}
	if state := containerState(t, env.engine, container); state != "running" {
		t.Error("the stack is", state)
	}
}

type countingWriter int64

func (c *countingWriter) Write(p []byte) (int, error) {
	*c += countingWriter(len(p))
	return len(p), nil
}
