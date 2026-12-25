//go:build integration

package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// moveSide is one host of a move, on an engine of its own.
type moveSide struct {
	t      *testing.T
	h      *host.Host
	kind   string
	socket string
	bind   string
	state  string
}

// moveSideOf opens a host on "docker unix:///…" or "podman unix:///…".
func moveSideOf(t *testing.T, ctx context.Context, env, bind, state string) *moveSide {
	t.Helper()
	kind, socket, _ := strings.Cut(os.Getenv(env), " ")
	if socket == "" {
		t.Skip("set DILL_TEST_MOVE_OLD and DILL_TEST_MOVE_NEW to an engine and its socket, such as docker unix:///var/run/docker.sock")
	}
	pkl, err := exec.LookPath("pkl")
	if err != nil {
		t.Fatal("pinned Pkl required")
	}
	if err := errors.Join(os.Chmod(state, 0o700), os.MkdirAll(bind, 0o755)); err != nil {
		t.Fatal(err)
	}
	s := &moveSide{t: t, kind: kind, socket: socket, bind: bind, state: state}
	s.pull(moveImage)
	s.pull(applyImage)
	s.h, err = host.Open(ctx, host.Options{Engine: host.EngineKind(kind), Socket: socket, StateDir: state, SecretsDir: "/run/dill/secrets",
		PklPath: pkl, PklCacheDir: t.TempDir(), MoveImage: func(context.Context) (string, error) { return moveImage, nil }})
	if err != nil {
		t.Fatal(kind, err, failureDetail(err))
	}
	marker := orchestrator.NewStateMarker(state, 0, "").Name
	t.Cleanup(func() {
		s.h.Close()
		_, _ = s.try("volume", "rm", marker)
	})
	return s
}

// moveImage has the same base as Brine's.
const moveImage = "docker.io/library/debian:trixie-slim"

func (s *moveSide) command(args ...string) *exec.Cmd {
	if s.kind == "podman" {
		return exec.Command("podman", append([]string{"--remote", "--url", s.socket}, args...)...)
	}
	return exec.Command("docker", append([]string{"--host", s.socket}, args...)...)
}

func (s *moveSide) try(args ...string) (string, error) {
	out, err := s.command(args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (s *moveSide) run(args ...string) string {
	s.t.Helper()
	out, err := s.try(args...)
	if err != nil {
		s.t.Fatalf("%s %v: %v\n%s", s.kind, args, err, out)
	}
	return out
}

func (s *moveSide) pull(image string) {
	s.t.Helper()
	if _, err := s.try("image", "inspect", image); err != nil {
		s.run("pull", image)
	}
}

// in runs a script with a volume or folder at /data.
func (s *moveSide) in(source, script string) string {
	s.t.Helper()
	return s.run("run", "--rm", "--network=none", "--cap-add=SETFCAP", "-v", source+":/data", moveImage, "sh", "-ec", script)
}

func (s *moveSide) there(volume string) bool {
	_, err := s.try("volume", "inspect", volume)
	return err == nil
}

// listing is every file with its type, owner, mode, size, time, links,
// attributes and content.
func (s *moveSide) listing(source string) string {
	return s.in(source, `cd /data
find . -printf '%P %y %U %G %m %s %T@ %n %l\n' | LC_ALL=C sort
find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum
perl -e 'my $f = "/data/attributes"; for my $n ("user.note", "security.capability") { my $k = $n; my $v = "\0" x 64; my $r = syscall(191, $f, $k, $v, 64); print "$n $r ", unpack("H*", $r > 0 ? substr($v, 0, $r) : ""), "\n" }'
test "$(stat -c %b sparse)" -lt 1000 && echo still sparse`)
}

const fillVolume = `cd /data
mkdir -p a/deep empty; echo one > a/one; echo two > a/deep/two
ln a/one linked; ln -s a/one symbolic; ln -s /nowhere broken; mkfifo pipe
truncate -s 200M sparse; printf middle | dd of=sparse bs=1 seek=100000000 conv=notrunc 2>/dev/null
echo x > attributes
chown 999:1001 a/one attributes; chown -h 70:70 symbolic; chown 65534:65534 a/deep/two; chmod 4750 a/one; chmod 1777 empty; chmod 600 a/deep/two
touch -d '2001-02-03 04:05:06.123456789' a/deep/two; touch -d '1969-01-01' "$(printf 'odd\nname')"
perl -e 'my ($f, $n, $k, $u) = ("/data/attributes", "user.note", "security.capability", "v"); syscall(188, $f, $n, $u, 1, 0) == 0 or die "user $!"; my $c = pack("V5", 0x02000001, 1024, 0, 0, 0); syscall(188, $f, $k, $c, 20, 0) == 0 or die "capability $!"'
chown 999:1000 .; chmod 2770 .; touch -d '2010-01-01 00:00:00.5' .`

type moveFixture struct {
	t        *testing.T
	ctx      context.Context
	old, new *moveSide
	stack    string
	root     string
	id       string
}

func newMoveFixture(t *testing.T) *moveFixture {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// The second Docker sees the folder that its socket is in.
	if shared := os.Getenv("DILL_TEST_MOVE_SHARED"); shared != "" {
		if base, err = os.MkdirTemp(shared, "move"); err != nil {
			t.Fatal(err)
		}
	}
	f := &moveFixture{t: t, ctx: ctx, stack: fmt.Sprintf("dill-it-move-%d", time.Now().UnixNano()), root: filepath.Join(base, "project")}
	f.id = f.newID()
	f.old = moveSideOf(t, ctx, "DILL_TEST_MOVE_OLD", filepath.Join(base, "old"), t.TempDir())
	f.new = moveSideOf(t, ctx, "DILL_TEST_MOVE_NEW", filepath.Join(base, "new"), t.TempDir())
	schema, err := os.ReadFile(filepath.Join(repoRoot(t), "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("dill.pkl", string(schema))
	f.write("files/config", "from the project\n")
	f.write("main.pkl", `amends "dill.pkl"
config { services { ["app"] {
  image = "`+applyImage+`"; pullPolicy = "missing"
  command = List("sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done")
  mounts { new VolumeMount { volume = "data"; target = "/data" }; new VolumeMount { volume = "ext"; target = "/ext" }; new BindMount { source = "./files"; target = "/files" } }
} } volumes { ["data"] { labels { ["kind"] = "test" } }; ["ext"] { ownership = "external"; name = "`+f.stack+`-ext" } } }
`)
	t.Cleanup(func() {
		for _, s := range []*moveSide{f.old, f.new} {
			for _, c := range []string{f.stack + "-app-1", f.stack + "-app", f.stack + "_app"} {
				_, _ = s.try("rm", "-f", c)
			}
			left, _ := s.try("ps", "-aq", "--filter", "label=dill.stack="+f.stack)
			for _, id := range strings.Fields(left) {
				_, _ = s.try("rm", "-f", id)
			}
			// Files of other owners go with a container's rights.
			_, _ = s.try("run", "--rm", "-v", s.bind+":/data", moveImage, "find", "/data", "-mindepth", "1", "-delete")
			for _, v := range []string{f.stack + "_data", f.stack + "-ext", orchestrator.MoveMarkName(f.stack)} {
				_, _ = s.try("volume", "rm", v)
			}
			_, _ = s.try("network", "rm", f.stack)
		}
		_ = os.RemoveAll(base)
	})
	return f
}

func (f *moveFixture) newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func (f *moveFixture) write(name, text string) {
	f.t.Helper()
	path := filepath.Join(f.root, name)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *moveFixture) recipe(s *moveSide) host.Recipe {
	return host.Recipe{Root: f.root, Entrypoint: "main.pkl", BindRoot: s.bind, ShipBinds: true}
}

func (f *moveFixture) apply(s *moveSide, action host.Action) error {
	f.t.Helper()
	recipe := f.recipe(s)
	recipe.ShipBinds = action == host.Up
	r := host.Request{Action: action, Stack: f.stack, Recipe: &recipe}
	plan, err := s.h.Plan(f.ctx, r)
	if err != nil {
		return err
	}
	res, err := s.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.newID(), Request: r, Digest: plan.Digest}, func(host.Event) {})
	if err == nil && res.Outcome != host.OutcomeSucceeded {
		err = fmt.Errorf("%s: %+v", action, res)
	}
	return err
}

func (f *moveFixture) ok(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err, failureDetail(err))
	}
}

func (f *moveFixture) refused(err error, want host.Reason) {
	f.t.Helper()
	var failure *host.Error
	if !errors.As(err, &failure) || failure.Reason != want {
		f.t.Fatalf("want %s: %v %s", want, err, failureDetail(err))
	}
}

func (f *moveFixture) mark(s *moveSide, role host.MoveRole, items []host.MoveItem) error {
	_, err := s.h.MarkMove(f.ctx, host.MoveMark{Stack: f.stack, ID: f.id, Role: role, OtherHost: "the other one", Items: items, BindRoot: s.bind})
	return err
}

func (f *moveFixture) ref(item host.MoveItem) host.MoveRef {
	return host.MoveRef{Stack: f.stack, ID: f.id, Kind: item.Kind, Name: item.Name}
}

// copy reads an item into the new host, through change if set.
func (f *moveFixture) copy(item host.MoveItem, change func(io.Reader) io.Reader) error {
	pr, pw := io.Pipe()
	var end host.MoveDataEnd
	var read error
	done := make(chan struct{})
	go func() {
		defer close(done)
		end, read = f.old.h.ReadMoveData(f.ctx, f.ref(item), pw)
		pw.CloseWithError(read)
	}()
	var r io.Reader = pr
	if change != nil {
		r = change(pr)
	}
	_, err := f.new.h.WriteMoveData(f.ctx, f.ref(item), r, func() host.MoveDataEnd { return end })
	pr.CloseWithError(errors.New("the writer ended"))
	<-done
	return err
}

func (f *moveFixture) verify(item host.MoveItem) error {
	_, err := f.new.h.VerifyMoveData(f.ctx, f.ref(item), nil)
	return err
}

// up deploys the stack on the old host and fills its data.
func (f *moveFixture) up() (volume, external host.MoveItem) {
	f.t.Helper()
	f.old.run("volume", "create", f.stack+"-ext")
	f.ok(f.apply(f.old, host.Up))
	f.old.in(f.stack+"_data", fillVolume)
	f.old.in(f.stack+"-ext", "echo external > /data/f; chown 1:2 /data/f")
	f.old.in(filepath.Join(f.old.bind, "files"), "echo written > /data/by-the-app; chown 33:33 /data/by-the-app")
	return host.MoveItem{Kind: host.Volume, Name: f.stack + "_data"}, host.MoveItem{Kind: host.Volume, Name: f.stack + "-ext", External: true}
}

func (f *moveFixture) survey() host.MoveSurvey {
	f.t.Helper()
	s, err := f.old.h.SurveyMove(f.ctx, f.stack, f.recipe(f.old), nil)
	f.ok(err)
	return s
}

func codes(reasons []host.MoveReason) []string {
	var out []string
	for _, r := range reasons {
		if !r.Warning {
			out = append(out, r.Code)
		}
	}
	return out
}

// A stack moves with all of its data, starts on neither host meanwhile, and
// stays off the old one.
func TestHostMove(t *testing.T) {
	f := newMoveFixture(t)
	volume, _ := f.up()
	survey := f.survey()
	if got := codes(survey.Reasons); len(got) > 0 || len(survey.Items) != 3 {
		t.Fatalf("survey: %+v", survey)
	}
	for _, item := range survey.Items {
		if item.SizeBytes == nil || item.MaxID == nil {
			t.Fatalf("not measured: %+v", item)
		}
		if item.Name == volume.Name && (*item.MaxID != 65534 || *item.SizeBytes > 1<<20 || *item.Files != 12) {
			t.Fatalf("measured %d bytes, %d files, ID %d", *item.SizeBytes, *item.Files, *item.MaxID)
		}
		if item.Kind == host.Folder && !slices.Equal(item.Delivered, []string{"config"}) {
			t.Fatalf("delivered: %v", item.Delivered)
		}
	}
	target, err := f.new.h.CheckMoveTarget(f.ctx, f.stack, f.recipe(f.new), survey)
	f.ok(err)
	var want []string
	if f.old.kind != f.new.kind {
		want = []string{host.MoveEngineKind}
	}
	if got := codes(target.Reasons); !slices.Equal(got, want) || target.Plan == nil || target.Plan.Digest != "" {
		t.Fatalf("target: %+v", target)
	}

	f.refused(f.mark(f.old, host.MoveSource, survey.Items), host.ReasonMoveState)
	f.ok(f.apply(f.old, host.Down))
	before := f.old.listing(volume.Name)
	for range 2 {
		f.ok(f.mark(f.old, host.MoveSource, survey.Items))
		f.ok(f.mark(f.new, host.MoveTarget, survey.Items))
	}
	for _, s := range []*moveSide{f.old, f.new} {
		f.refused(f.apply(s, host.Up), host.ReasonStackMoving)
	}
	_, err = f.new.h.FinishMove(f.ctx, f.stack, f.id)
	f.refused(err, host.ReasonMoveState)

	for _, item := range survey.Items {
		f.ok(f.copy(item, nil))
		f.ok(f.verify(item))
	}
	if after := f.new.listing(volume.Name); after != before {
		t.Fatalf("the copy differs:\n%s\nfrom\n%s", after, before)
	}
	for range 2 {
		state, err := f.new.h.FinishMove(f.ctx, f.stack, f.id)
		f.ok(err)
		if state.State != host.MoveFinished {
			t.Fatal(state)
		}
	}
	_, err = f.new.h.CancelMove(f.ctx, f.stack, f.id)
	f.refused(err, host.ReasonMoveState)
	f.ok(f.apply(f.new, host.Up))
	if got := f.new.run("run", "--rm", "-v", filepath.Join(f.new.bind, "files")+":/data", moveImage, "sh", "-c", "cat /data/*; stat -c %u /data/by-the-app"); got != "written\nfrom the project\n33" {
		t.Fatalf("folder: %q", got)
	}
	f.refused(f.apply(f.old, host.Up), host.ReasonStackMoving)
	if again := f.old.listing(volume.Name); again != before {
		t.Fatal("the move changed the old volume")
	}
	// The old copy can be returned to, and the state says so.
	_, err = f.old.h.CancelMove(f.ctx, f.stack, f.id)
	f.ok(err)
	if again := f.old.listing(volume.Name); again != before {
		t.Fatal("the cancel changed the old volume")
	}
}

// marked is a stack that is down and marked, with one volume of random data to
// copy.
func (f *moveFixture) marked() host.MoveItem {
	f.t.Helper()
	volume, _ := f.up()
	f.ok(f.apply(f.old, host.Down))
	f.old.in(volume.Name, "head -c 60000000 /dev/urandom > /data/large")
	items := []host.MoveItem{volume}
	f.ok(f.mark(f.old, host.MoveSource, items))
	f.ok(f.mark(f.new, host.MoveTarget, items))
	return volume
}

// atFirst runs what once the first bytes have passed.
func atFirst(r io.Reader, what func()) io.Reader {
	first := true
	return moveReaderFunc(func(p []byte) (int, error) {
		n, err := r.Read(p)
		if first && n > 0 {
			first = false
			what()
		}
		return n, err
	})
}

// during runs what while the copy goes on, slowly until it is done. The stream
// must not stand still: Docker removes a container only once its output is read.
// The caller waits for what.
func during(r io.Reader, running *sync.WaitGroup, what func()) io.Reader {
	done := make(chan struct{})
	started := atFirst(r, func() { running.Go(func() { defer close(done); what() }) })
	return moveReaderFunc(func(p []byte) (int, error) {
		n, err := started.Read(p[:min(len(p), 32<<10)])
		select {
		case <-done:
		case <-time.After(20 * time.Millisecond):
		}
		return n, err
	})
}

type moveReaderFunc func([]byte) (int, error)

func (f moveReaderFunc) Read(p []byte) (int, error) { return f(p) }

// No damaged, cut or changed copy is ever verified, and none is left behind.
func TestHostMoveDamage(t *testing.T) {
	f := newMoveFixture(t)
	item := f.marked()
	helper := orchestrator.MoveMarkName(f.stack) + "-helper"
	gone := func(what string) {
		t.Helper()
		if f.new.there(item.Name) {
			t.Fatalf("%s: a volume is left", what)
		}
		f.refused(f.verify(item), host.ReasonMoveState)
		for _, s := range []*moveSide{f.old, f.new} {
			if _, err := s.try("container", "inspect", helper); err == nil {
				t.Fatalf("%s: a helper container is left", what)
			}
		}
	}
	var running sync.WaitGroup
	for what, change := range map[string]func(io.Reader) io.Reader{
		"cut": func(r io.Reader) io.Reader { return io.LimitReader(r, 20<<20) },
		"broken": func(r io.Reader) io.Reader {
			return io.MultiReader(io.LimitReader(r, 20<<20), moveReaderFunc(func([]byte) (int, error) { return 0, errors.New("the link is gone") }))
		},
		"killed reader": func(r io.Reader) io.Reader {
			return during(r, &running, func() { _, _ = f.old.try("rm", "-f", helper) })
		},
		"killed writer": func(r io.Reader) io.Reader {
			return during(r, &running, func() { _, _ = f.new.try("rm", "-f", helper) })
		},
		"changed file": func(r io.Reader) io.Reader {
			return during(r, &running, func() { f.old.in(item.Name, "echo more >> /data/large") })
		},
	} {
		t.Log(what)
		err := f.copy(item, change)
		running.Wait()
		f.refused(err, host.ReasonCopyFailed)
		t.Log(failureDetail(err))
		gone(what)
	}

	// A byte that changed on the way, and one that changed on the disk.
	f.ok(f.copy(item, func(r io.Reader) io.Reader {
		at := 0
		return moveReaderFunc(func(p []byte) (int, error) {
			n, err := r.Read(p)
			if i := 30<<20 - at; i >= 0 && i < n {
				p[i] ^= 1
			}
			at += n
			return n, err
		})
	}))
	f.refused(f.verify(item), host.ReasonCopyDiffers)
	gone("changed on the way")
	f.ok(f.copy(item, nil))
	f.new.in(item.Name, `printf '\0' | dd of=/data/large bs=1 seek=12345678 conv=notrunc 2>/dev/null; touch -r /data/a/one /data/large`)
	f.refused(f.verify(item), host.ReasonCopyDiffers)
	gone("changed on the disk")

	// A caller that goes away ends the copy on both hosts.
	ctx, cancel := context.WithCancel(f.ctx)
	whole := f.ctx
	f.ctx = ctx
	err := f.copy(item, func(r io.Reader) io.Reader { return atFirst(r, cancel) })
	f.ctx = whole
	f.refused(err, host.ReasonCancelled)
	gone("cancelled")

	// Only this move's volume is replaced.
	f.new.run("volume", "create", item.Name)
	f.new.in(item.Name, "echo precious > /data/f")
	f.refused(f.copy(item, nil), host.ReasonMoveState)
	if got := f.new.in(item.Name, "cat /data/f"); got != "precious" {
		t.Fatal(got)
	}
	f.new.run("volume", "rm", item.Name)

	f.ok(f.copy(item, nil))
	f.ok(f.verify(item))
	for _, s := range []*moveSide{f.new, f.old} {
		for range 2 {
			state, err := s.h.CancelMove(f.ctx, f.stack, f.id)
			f.ok(err)
			if state.State != host.MoveCancelled {
				t.Fatal(state)
			}
		}
	}
	if f.new.there(item.Name) || !f.old.there(item.Name) {
		t.Fatal("a cancel deletes what the move wrote, on the new host only")
	}
	f.ok(f.apply(f.old, host.Up))
}

// A reader that nobody waits for any more is removed when the host opens again,
// and that of another Dill on the same engine is not.
func TestHostMoveSweepsHelpers(t *testing.T) {
	f := newMoveFixture(t)
	f.survey() // reads the data, as a move does before anything else
	start := func(stack string) string {
		name := orchestrator.MoveMarkName(stack) + "-helper"
		f.old.run("run", "-d", "--name", name, "--label", orchestrator.MoveHelperLabel+"="+stack, applyImage, "sleep", "600")
		t.Cleanup(func() { _, _ = f.old.try("rm", "-f", name) })
		return name
	}
	own, other := start(f.stack), start(f.stack+"-other")
	moveSideOf(t, f.ctx, "DILL_TEST_MOVE_OLD", f.old.bind, f.old.state)
	if _, err := f.old.try("container", "inspect", own); err == nil {
		t.Error("the helper is still there")
	}
	if _, err := f.old.try("container", "inspect", other); err != nil {
		t.Error("another Dill's helper is gone:", err)
	}
}

// A full disk ends the copy, and leaves nothing and no harm.
func TestHostMoveFullDisk(t *testing.T) {
	small := os.Getenv("DILL_TEST_MOVE_SMALL")
	if small == "" {
		t.Skip("set DILL_TEST_MOVE_SMALL to a file system with less than 50 MB that both engines see")
	}
	f := newMoveFixture(t)
	if err := os.MkdirAll(filepath.Join(f.old.bind, "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.old.in(filepath.Join(f.old.bind, "files"), "head -c 60000000 /dev/urandom > /data/large")
	f.new.bind = filepath.Join(small, f.stack)
	f.ok(os.Mkdir(f.new.bind, 0o755))
	t.Cleanup(func() { os.RemoveAll(f.new.bind) })
	item := host.MoveItem{Kind: host.Folder, Name: "files"}
	survey := f.survey()
	target, err := f.new.h.CheckMoveTarget(f.ctx, f.stack, f.recipe(f.new), survey)
	f.ok(err)
	if !slices.Contains(codes(target.Reasons), host.MoveDiskSpace) {
		t.Fatalf("target: %+v", target.Reasons)
	}
	f.ok(f.mark(f.old, host.MoveSource, []host.MoveItem{item}))
	f.ok(f.mark(f.new, host.MoveTarget, []host.MoveItem{item}))
	err = f.copy(item, nil)
	f.refused(err, host.ReasonCopyFailed)
	if text := failureDetail(err); !strings.Contains(text, "No space left") && !strings.Contains(text, "Wrote only") {
		t.Fatal(failureDetail(err))
	}
	left, err := os.ReadDir(f.new.bind)
	if err != nil || len(left) > 0 {
		t.Fatal(left, err)
	}
}
