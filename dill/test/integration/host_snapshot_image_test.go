//go:build integration

package integration

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// snapshotTags are the tags that hold the images of the stack's snapshots.
func (f snapshotFixture) snapshotTags() []string {
	f.t.Helper()
	// The repository of this stack, whatever the service.
	stack, _, _ := strings.Cut(strings.TrimPrefix(orchestrator.SnapshotImageRepository(f.stack, ""), "localhost/dill-snapshot/"), "/")
	out, err := runEngineRaw(f.t, f.env, "images", "--format", "{{.Repository}}:{{.Tag}}")
	if err != nil {
		f.t.Log("listing images:", err)
	}
	var tags []string
	for _, ref := range strings.Fields(string(out)) {
		if strings.HasPrefix(ref, "localhost/dill-snapshot/"+stack+"/") {
			tags = append(tags, ref)
		}
	}
	slices.Sort(tags)
	return tags
}

// Each saved snapshot's image stays on the engine, with no replaced image kept
// at all, until it expires, and past a teardown.
func TestHostApplySnapshotImages(t *testing.T) {
	f := snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.KeepImages = 0 })}
	f.removeVolumes()
	f.removeMarks()

	// version builds an image under a name of its own, which is then the only
	// one the engine has for it besides Dill's.
	version := func(n string) string {
		t.Helper()
		name := "localhost/dill-test/" + f.stack + ":v" + n
		dir := t.TempDir()
		file := filepath.Join(dir, "Containerfile")
		if err := os.WriteFile(file, []byte("FROM "+applyImage+"\nLABEL version="+n+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runEngine(t, f.env, "build", "-q", "-f", file, "-t", name, dir)
		t.Cleanup(func() { _, _ = runEngineRaw(t, f.env, "rmi", name) })
		return name
	}
	var images []string
	for _, n := range []string{"1", "2", "3", "4", "5"} {
		images = append(images, version(n))
	}
	use := func(image string) host.Request {
		return f.use(image, strings.Replace(restoreData, "save =", "keep { count = 3 }; save =", 1))
	}
	id := func(name string) string {
		t.Helper()
		return strings.TrimPrefix(runEngine(t, f.env, "image", "inspect", "--format", "{{.Id}}", name), "sha256:")
	}
	here := func(image string) bool {
		t.Helper()
		_, err := runEngineRaw(t, f.env, "image", "inspect", image)
		return err == nil
	}
	saved := func() (out []host.SnapshotRecord) {
		for _, r := range f.records() {
			if r.State == host.SnapshotSaved {
				out = append(out, r)
			}
		}
		return out
	}
	// tagged checks that exactly the saved ones have a tag, each on its image.
	tagged := func(when string) {
		t.Helper()
		var got, want []string
		for _, ref := range f.snapshotTags() {
			_, tag, _ := strings.Cut(ref, ":")
			got = append(got, tag+" "+id(ref))
		}
		for _, r := range saved() {
			want = append(want, r.ID+" "+strings.TrimPrefix(r.ImageID, "sha256:"))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatal(when, "tags", got, "saved", want)
		}
	}

	f.succeed(use(images[0]))
	f.write("v1")
	// The engine forgets each replaced version but for Dill's tag.
	for i := 1; i < 4; i++ {
		f.succeed(use(images[i]))
		f.write("v" + string(rune('1'+i)))
		runEngine(t, f.env, "rmi", images[i-1])
		tagged("update " + images[i])
	}
	if len(saved()) != 3 {
		t.Fatal(f.records())
	}
	oldest := saved()[2]
	f.succeed(use(images[4]))
	f.write("v5")
	runEngine(t, f.env, "rmi", images[3])
	// The one past the count has expired: its tag alone went, and its image.
	tagged("expiry")
	if len(saved()) != 3 || slices.ContainsFunc(saved(), func(r host.SnapshotRecord) bool { return r.ID == oldest.ID }) || here(oldest.ImageID) {
		t.Fatal(f.records(), here(oldest.ImageID))
	}

	restore := func(record host.SnapshotRecord, image, want string) {
		t.Helper()
		r := use(image)
		r.Restore = map[string]string{"db": record.ID}
		r.Images = map[string]string{"db": record.ImageID}
		f.succeed(r)
		if got := f.data(); got != want {
			t.Fatal("restored", got, "want", want)
		}
	}
	// The oldest saved one, taken of version 2.
	second := saved()[2]
	restore(second, images[4], "v2")
	safety := saved()[0]
	if safety.Kind != host.SnapshotSafety {
		t.Fatal(f.records())
	}
	tagged("restore")

	// The safety copy's image, which nothing else names once the recipe's is
	// removed, is kept past a teardown that removes the recipe's name.
	down := f.removal(host.Teardown, true)
	p := f.plan(down)
	if slices.ContainsFunc(p.Changes, func(c host.Change) bool { return strings.Contains(c.Resource.Name, "dill-snapshot/") }) {
		t.Fatal("teardown lists them:", p.Changes)
	}
	before := f.snapshotTags()
	if res, err := f.apply(down, p); err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal("teardown:", err, failureDetail(err), res)
	}
	if got := f.snapshotTags(); !slices.Equal(got, before) || here(images[4]) {
		t.Fatal(got, before, "the recipe's name is left:", here(images[4]))
	}
	if !here(safety.ImageID) {
		t.Fatal("the safety copy's image went with the teardown")
	}
	images[4] = version("5")
	f.succeed(use(images[4]))
	restore(safety, images[4], "v5")

	// dill's own teardown, too, untags the recipe's image and leaves these.
	use(images[4])
	before = f.snapshotTags()
	teardown := exec.Command(f.bin, "--engine", f.env, "-f", filepath.Join(f.root, "main.pkl"), "-p", f.stack, "teardown", "--yes")
	teardown.Env = append(os.Environ(), "VALUE=x")
	// It leaves the network, which it cannot remove safely by name, and says so.
	out, err := teardown.CombinedOutput()
	if err != nil && (!strings.Contains(string(out), "cannot guarantee identity-safe removal") || strings.Contains(string(out), "remove image (")) {
		t.Fatal("dill teardown:", err, string(out))
	}
	if got := f.snapshotTags(); !slices.Equal(got, before) || here(images[4]) {
		t.Fatal(got, before, "the recipe's name is left:", here(images[4]))
	}
}
