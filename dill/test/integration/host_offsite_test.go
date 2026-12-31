//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// The published restic and rclone blocks, against a server in a second
// container. Dill refuses secret files on rootless engines, and only root can
// write them, so this runs as root:
//
//	sudo env PATH=$PATH DILL_TEST_ENGINE=docker go test -tags ...,integration ./dill/test/integration -run Offsite

const (
	offsitePassword = "synthetic-offsite-password"
	restServerImage = "docker.io/restic/rest-server:0.14.0"
	resticImage     = "docker.io/restic/restic:0.18.1"
	rcloneImage     = "docker.io/rclone/rclone:1.71.2"
	offsiteAlpine   = "docker.io/library/alpine:3.22"
)

type offsiteFixture struct {
	snapshotFixture
	kind, address string
	// limit is the snapshot block's timeout, or "".
	limit string
}

func newOffsiteFixture(t *testing.T, kind string) *offsiteFixture {
	if os.Geteuid() != 0 {
		t.Skip("secret files are root's: run as root")
	}
	secrets := t.TempDir()
	f := &offsiteFixture{kind: kind, snapshotFixture: snapshotFixture{applyFixture: newApplyFixtureOn(t, func(_ string, o *host.Options) { o.SecretsDir = secrets })}}
	repo := repoRoot(t)
	for _, module := range []string{"offsite.pkl", "restic.pkl", "rclone.pkl"} {
		body, err := os.ReadFile(filepath.Join(repo, module))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.root, module), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, image := range []string{applyImage, snapshotOtherImage, offsiteAlpine, restServerImage, resticImage, rcloneImage} {
		runEngine(t, f.env, "pull", image)
	}
	f.removeVolumes()
	f.removeMarks()
	t.Cleanup(func() { _, _ = runEngineRaw(t, f.env, "volume", "rm", "-f", f.stack+"_backup-tools") })
	return f
}

func (f *offsiteFixture) secret(name, value string) {
	f.t.Helper()
	dir := filepath.Join(f.options.SecretsDir, f.stack)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	_ = os.Remove(path)
	if err := os.WriteFile(path, []byte(value), 0o400); err != nil {
		f.t.Fatal(err)
	}
}

// server starts a server container; join puts it on the stack's network.
func (f *offsiteFixture) server(alias string, args ...string) string {
	f.t.Helper()
	name := f.stack + "-" + alias
	runEngine(f.t, f.env, append([]string{"run", "-d", "--name", name}, args...)...)
	f.t.Cleanup(func() { _, _ = runEngineRaw(f.t, f.env, "rm", "-f", "-v", name) })
	return name
}

func (f *offsiteFixture) join(alias string) {
	f.t.Helper()
	runEngine(f.t, f.env, "network", "connect", "--alias", alias, f.stack, f.stack+"-"+alias)
}

func (f *offsiteFixture) use(image, address string) host.Request {
	f.t.Helper()
	extra := `secretEnvironment { "RESTIC_REST_USERNAME"; "RESTIC_REST_PASSWORD" }`
	if f.kind == "rclone" {
		extra = ""
	}
	snapshot := "offsite.snapshot"
	if f.limit != "" {
		snapshot = "(offsite.snapshot) { timeout = " + f.limit + " }"
	}
	text := fmt.Sprintf(`amends "dill.pkl"
import "dill.pkl"
import "%[1]s.pkl"

local offsite = (%[1]s) {
  name = "app"
  address = %[2]q
  keep = 2
  readDays = 1
  %[3]s
  mounts { ["/data"] { volume = "data" } }
}

name = %[6]q
engine = %[4]q
secrets = offsite.secrets
jobs { ["tool"] = offsite.toolsJob; ["init"] = offsite.initJob; ["backup"] = offsite.backupJob }
services {
  ["db"] {
    image = %[5]q
    restart = "no"
    command { "sh"; "-c"; "trap 'exit 0' TERM; httpd -f -p 8080 -h /data & wait" }
    mounts { ["/data"] { volume = "data" } }
    hooks { beforeUp { ["tool"] {} } }
    snapshot = %[7]s
  }
}
volumes { ["data"] {}; ["backup-tools"] {} }
`, f.kind, address, extra, f.env, image, f.stack, snapshot)
	if err := os.WriteFile(filepath.Join(f.root, "main.pkl"), []byte(text), 0o600); err != nil {
		f.t.Fatal(err)
	}
	r := f.request()
	r.Recipe.Variables = map[string]string{}
	r.Timeout = 3 * time.Minute
	return r
}

func (f *offsiteFixture) job(name string) (host.Result, error) {
	f.t.Helper()
	r := f.use(applyImage, f.address)
	r.Action, r.JobName, r.Timeout = host.Job, name, 0
	return f.apply(r, f.plan(r))
}

func (f *offsiteFixture) ran(name string) {
	f.t.Helper()
	if res, err := f.job(name); err != nil || res.Outcome != host.OutcomeSucceeded {
		for job := range strings.FieldsSeq(runEngine(f.t, f.env, "ps", "-a", "--format", "{{.Names}}", "--filter", "name=dill-job-")) {
			f.t.Log(runEngine(f.t, f.env, "logs", job))
		}
		f.t.Fatal(name, err, failureDetail(err))
	}
}

// Copies as earlier releases named them: one of a run by hand, and a newer one
// that Brine named.
const (
	namedByHand  = "20260101T000000Z-manual"
	namedByBrine = "20260102T000000Z-0123abcd"
)

// backUp runs the backup job and checks that the two newest are kept: the one
// before it, and the new one, named by the second it ran. It returns that name.
func (f *offsiteFixture) backUp(before string, names func() []string) string {
	f.t.Helper()
	time.Sleep(time.Second) // two runs of one second would share a name
	f.ran("backup")
	kept := names()
	slices.Sort(kept)
	if len(kept) != 2 || kept[0] != before {
		f.t.Fatal("kept", kept, "after", before)
	}
	if _, err := time.Parse("20060102T150405Z", kept[1]); err != nil {
		f.t.Fatal("named", kept[1])
	}
	return kept[1]
}

// refused updates to the other image and expects the save to stop it, with the
// service as it was.
func (f *offsiteFixture) refused(why, address string) {
	f.t.Helper()
	before, _ := f.container()
	r := f.use(f.other(), address)
	res, err := f.apply(r, f.plan(r))
	if err == nil || res.Reason != host.ReasonSnapshotFailed {
		f.t.Fatal(why, err, failureDetail(err), res)
	}
	if after, running := f.container(); after != before || !running {
		f.t.Fatal(why, "the service was touched")
	}
}

// other is the image the service does not run now.
func (f *offsiteFixture) other() string {
	f.t.Helper()
	if strings.Contains(runEngine(f.t, f.env, "inspect", "--format", "{{.Config.Image}}", f.name()), snapshotOtherImage[strings.Index(snapshotOtherImage, "/"):]) {
		return applyImage
	}
	return snapshotOtherImage
}

// jobImages is what a restore has to name for the hooked job, as Brine does.
func (f *offsiteFixture) jobImages() map[string]string {
	f.t.Helper()
	image := resticImage
	if f.kind == "rclone" {
		image = rcloneImage
	}
	return map[string]string{"tool": runEngine(f.t, f.env, "image", "inspect", "--format", "{{.Id}}", image)}
}

// latest is the newest saved snapshot.
func (f *offsiteFixture) latest() host.SnapshotRecord {
	f.t.Helper()
	var out host.SnapshotRecord
	for _, record := range f.records() {
		if record.State == host.SnapshotSaved && record.Kind != host.SnapshotSafety && record.Created.After(out.Created) {
			out = record
		}
	}
	return out
}

// damageAndRestore saves "old", overwrites it, and puts it back.
func (f *offsiteFixture) damageAndRestore() {
	f.t.Helper()
	f.write("old")
	f.succeed(f.use(f.other(), f.address))
	record := f.latest()
	f.write("damaged")
	r := f.use(applyImage, f.address)
	r.Restore = map[string]string{"db": record.ID}
	r.Images = map[string]string{"db": record.ImageID}
	r.JobImages = f.jobImages()
	f.succeed(r)
	if got := f.data(); got != "old" {
		f.t.Fatal("restored", got)
	}
}

// removal expires snapshots and has them removed: also one already gone.
func (f *offsiteFixture) removal(gone func(id string), left func() []string) {
	f.t.Helper()
	for range 2 {
		f.succeed(f.use(f.other(), f.address))
	}
	r := f.use(f.other(), f.address)
	r.RemoveSnapshots = true
	p := f.plan(r)
	if len(p.Removals) != 1 || len(p.Removals[0].Snapshots) == 0 {
		f.t.Fatalf("%+v", p.Removals)
	}
	gone(p.Removals[0].Snapshots[0].ID)
	res, err := f.apply(r, p)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		f.t.Fatal(err, failureDetail(err), res)
	}
	for _, item := range res.Resources {
		if item.Verb == host.VerbRemove {
			f.t.Logf("remove %s %s %q", item.Resource.Name, item.State, item.Detail)
		}
	}
	kept := left()
	for _, s := range p.Removals[0].Snapshots {
		if slices.Contains(kept, s.ID) {
			f.t.Fatal("still there", s.ID, kept)
		}
	}
	if !slices.Contains(kept, f.latest().ID) {
		f.t.Fatal("the newest is gone", kept)
	}
	for _, record := range f.records() {
		if record.State == host.SnapshotRemoveFailed || record.State == host.SnapshotRemoveUnknown {
			f.t.Fatal(record)
		}
	}
}

// cut stops the server while a large save is on its way to it. restic goes on
// trying for a quarter of an hour, so the block's time limit ends it.
func (f *offsiteFixture) cut(server string) {
	f.t.Helper()
	runEngine(f.t, f.env, "exec", f.name(), "sh", "-c", "dd if=/dev/urandom of=/data/big bs=1M count=600 2>/dev/null")
	before, _ := f.container()
	f.limit = "40.s"
	r := f.use(f.other(), f.address)
	p := f.plan(r)
	f.limit = ""
	done := make(chan error, 1)
	go func() {
		_, err := f.apply(r, p)
		done <- err
	}()
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		if out, _ := runEngineRaw(f.t, f.env, "ps", "--format", "{{.Names}}"); strings.Contains(out, "dill-snapshot-") {
			break
		}
		if time.Since(start) > time.Minute {
			f.t.Fatal("no snapshot container")
		}
	}
	time.Sleep(3 * time.Second)
	runEngine(f.t, f.env, "kill", server)
	if err := <-done; reasonOf(f.t, err) != host.ReasonSnapshotFailed {
		f.t.Fatal("cut", err, failureDetail(err))
	}
	if after, running := f.container(); after != before || !running {
		f.t.Fatal("cut: the service was touched")
	}
}

func (f *offsiteFixture) restic(args ...string) string {
	f.t.Helper()
	return runEngine(f.t, f.env, append([]string{"run", "--rm", "--network", f.stack,
		"-e", "RESTIC_REPOSITORY=" + f.address, "-e", "RESTIC_PASSWORD=" + offsitePassword,
		"-e", "RESTIC_REST_USERNAME=app", "-e", "RESTIC_REST_PASSWORD=" + offsitePassword, resticImage, "--no-cache"}, args...)...)
}

func (f *offsiteFixture) tags(prefix string) (out []string) {
	f.t.Helper()
	for part := range strings.SplitSeq(f.restic("snapshots", "--json"), `"`) {
		if id, ok := strings.CutPrefix(part, prefix); ok && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

func TestOffsiteRestic(t *testing.T) {
	f := newOffsiteFixture(t, "restic")
	f.address = "rest:http://nas:8000/app"
	for _, name := range []string{"backup-password", "backup-restic-rest-password"} {
		f.secret(name, offsitePassword)
	}
	f.secret("backup-restic-rest-username", "app")
	nas := f.server("nas", restServerImage)
	f.server("full", "--tmpfs", "/data:size=2m", "-e", "OPTIONS=--no-auth", restServerImage)
	time.Sleep(2 * time.Second)
	runEngine(t, f.env, "exec", nas, "create_user", "app", offsitePassword)
	runEngine(t, f.env, "restart", nas) // it reads the users as it starts
	f.succeed(f.use(applyImage, f.address))
	f.join("nas")
	f.join("full")
	f.write("first")

	f.refused("no repository", f.address)
	f.ran("init")
	f.ran("init")

	f.damageAndRestore()

	// A wrong password stops an update, and the job says it failed.
	f.secret("backup-password", "wrong")
	f.refused("wrong password", f.address)
	if _, err := f.job("backup"); err == nil {
		t.Fatal("a backup with a wrong password succeeded")
	}
	f.secret("backup-password", offsitePassword)

	// A destination with no room.
	good := f.address
	f.address = "rest:http://full:8000/app"
	f.ran("init")
	runEngine(t, f.env, "exec", f.name(), "sh", "-c", "dd if=/dev/urandom of=/data/big bs=1M count=4 2>/dev/null")
	f.refused("full destination", f.address)
	runEngine(t, f.env, "exec", f.name(), "rm", "/data/big")
	f.address = good

	f.removal(func(id string) {
		var ids []string
		for part := range strings.SplitSeq(f.restic("snapshots", "--json", "--tag", "dill-"+id), `,`) {
			if value, ok := strings.CutPrefix(part, `"id":"`); ok {
				ids = append(ids, strings.TrimRight(value, `"}]`))
			}
		}
		if len(ids) != 1 {
			t.Fatal(id, ids)
		}
		f.restic("forget", ids[0])
	}, func() []string { return f.tags("dill-") })

	// A snapshot that is not in the repository: the restore deletes nothing.
	record := f.latest()
	f.restic("forget", "--unsafe-allow-remove-all", "--tag", "dill-"+record.ID)
	f.write("kept")
	r := f.use(applyImage, f.address)
	r.Restore = map[string]string{"db": record.ID}
	r.Images = map[string]string{"db": record.ImageID}
	r.JobImages = f.jobImages()
	if res, err := f.apply(r, f.plan(r)); err == nil || res.Reason != host.ReasonSnapshotFailed || f.data() != "kept" {
		t.Fatal(err, res, f.data())
	}
	up := f.use(applyImage, f.address)
	up.AcceptData = []string{"db"}
	f.succeed(up)

	for _, name := range []string{namedByHand, namedByBrine} {
		f.restic("backup", "--host", "app", "--tag", "brine-backup", "--tag", "backup-"+name, "/etc/os-release")
	}
	names := func() []string { return f.tags("backup-") }
	last := f.backUp(namedByBrine, names)
	if len(f.tags("read-at-")) != 1 {
		t.Fatal("the first backup was not read back")
	}
	for range 2 {
		last = f.backUp(last, names)
	}

	f.cut(nas)
	runEngine(t, f.env, "start", nas)
	time.Sleep(2 * time.Second)
	f.succeed(f.use(f.other(), f.address))
}

func (f *offsiteFixture) folders(dir string) []string {
	f.t.Helper()
	out := runEngine(f.t, f.env, "exec", f.stack+"-nas", "sh", "-c", "ls /data/"+dir)
	return strings.Fields(out)
}

func TestOffsiteRclone(t *testing.T) {
	f := newOffsiteFixture(t, "rclone")
	f.address = "nas:backups"
	obscured := runEngine(t, f.env, "run", "--rm", rcloneImage, "obscure", offsitePassword)
	config := func(password string) {
		var text strings.Builder
		for _, remote := range []string{"nas", "full"} {
			fmt.Fprintf(&text, "[%s]\ntype = webdav\nvendor = rclone\nurl = http://%s:8080\nuser = app\npass = %s\n", remote, remote, password)
		}
		f.secret("backup-rclone", text.String())
	}
	config(obscured)
	// The test changes files behind the server's back, so it keeps no listing.
	serve := []string{rcloneImage, "serve", "webdav", "/data", "--addr", ":8080", "--user", "app", "--pass", offsitePassword, "--dir-cache-time", "0s"}
	nas := f.server("nas", serve...)
	f.server("full", append([]string{"--tmpfs", "/data:size=2m"}, serve...)...)
	f.succeed(f.use(applyImage, f.address))
	f.join("nas")
	f.join("full")
	f.write("first")

	f.refused("never made", f.address)
	f.ran("init")
	f.ran("init")

	f.damageAndRestore()

	config(runEngine(t, f.env, "run", "--rm", rcloneImage, "obscure", "wrong"))
	f.refused("wrong password", f.address)
	config(obscured)

	good := f.address
	f.address = "full:backups"
	f.ran("init")
	runEngine(t, f.env, "exec", f.name(), "sh", "-c", "dd if=/dev/urandom of=/data/big bs=1M count=4 2>/dev/null")
	f.refused("full destination", f.address)
	runEngine(t, f.env, "exec", f.name(), "rm", "/data/big")
	f.address = good

	f.removal(func(id string) {
		runEngine(t, f.env, "exec", nas, "rm", "-r", "/data/backups/"+f.stack+"/"+id)
	}, func() []string { return f.folders("backups/" + f.stack) })

	// An archive that is not the one saved: the restore deletes nothing.
	record := f.latest()
	runEngine(t, f.env, "exec", nas, "sh", "-c", "echo x >>/data/backups/"+f.stack+"/"+record.ID+"/data.tar")
	f.write("kept")
	r := f.use(applyImage, f.address)
	r.Restore = map[string]string{"db": record.ID}
	r.Images = map[string]string{"db": record.ImageID}
	r.JobImages = f.jobImages()
	if res, err := f.apply(r, f.plan(r)); err == nil || res.Reason != host.ReasonSnapshotFailed || f.data() != "kept" {
		t.Fatal(err, res, f.data())
	}
	up := f.use(applyImage, f.address)
	up.AcceptData = []string{"db"}
	f.succeed(up)

	for _, name := range []string{namedByHand, namedByBrine} {
		runEngine(t, f.env, "exec", nas, "sh", "-c", "mkdir -p /data/backups/app/backup-"+name+" && touch /data/backups/app/backup-"+name+"/data.tar.sha256")
	}
	names := func() (out []string) {
		for _, folder := range f.folders("backups/app") {
			if name, ok := strings.CutPrefix(folder, "backup-"); ok {
				out = append(out, name)
			}
		}
		return out
	}
	before, last := namedByBrine, f.backUp(namedByBrine, names)
	for range 2 {
		before, last = last, f.backUp(last, names)
	}
	want := []string{"backup-" + before, "backup-" + last, "last-read-back"}
	if got := f.folders("backups/app"); !slices.Equal(got, want) {
		t.Fatal(got)
	}

	f.cut(nas)
	runEngine(t, f.env, "start", nas)
	time.Sleep(2 * time.Second)
	f.succeed(f.use(f.other(), f.address))
}

// The guide's database: a dump taken while PostgreSQL runs, kept in a folder
// repository, and loaded into the stopped service's volume by a restore.
func TestOffsitePostgres(t *testing.T) {
	const pg, pgOther = "docker.io/library/postgres:17", "docker.io/library/postgres:17.5"
	f := newOffsiteFixture(t, "restic")
	runEngine(t, f.env, "pull", pg)
	runEngine(t, f.env, "pull", pgOther)
	t.Cleanup(func() {
		_, _ = runEngineRaw(t, f.env, "volume", "rm", "-f", f.stack+"_db", f.stack+"_dump")
	})
	// /tmp, so that an engine in a container sees the same folder.
	repo, err := os.MkdirTemp("/tmp", "offsite-repo-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repo) })
	f.secret("backup-password", offsitePassword)
	f.secret("db", "synthetic-db-password")
	use := func(image string) host.Request {
		t.Helper()
		text := fmt.Sprintf(`amends "dill.pkl"
import "dill.pkl"
import "restic.pkl"

local db = %q

local offsite = (restic) {
  name = "app"
  address = "/repo"
  folder = "/dump"
  snapshotImage = db
  before = "PGPASSWORD=$(cat /run/secrets/db) pg_dump -h db -U app -Fc -f /dump/app.dump app"
  after = """
    gosu postgres pg_ctl -D "$PGDATA" -w -o "-c listen_addresses= -k /tmp" start
    gosu postgres pg_restore --exit-on-error --clean --if-exists --create -h /tmp -U app -d postgres /dump/app.dump
    gosu postgres pg_ctl -D "$PGDATA" -w stop
    """
  mounts {
    ["/repo"] { bind = %q }
    ["/dump"] { volume = "dump" }
  }
}

name = %q
engine = %q
secrets = (offsite.secrets) { "db" }
jobs {
  ["tool"] = offsite.toolsJob
  ["init"] = offsite.initJob
  ["backup"] = (offsite.backupJob) {
    image = db
    dependsOn { "db" }
    secrets { ["db"] {} }
    mounts { ...offsite.toolsMounts }
  }
}
services {
  ["db"] {
    image = %q
    restart = "no"
    environment { ["POSTGRES_USER"] = "app"; ["POSTGRES_PASSWORD_FILE"] = "/run/secrets/db" }
    secrets { ["db"] {} }
    mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
    healthcheck { test = "pg_isready -h 127.0.0.1 -U app"; timeout = null; startPeriod = null; interval = 1.s; retries = 60 }
    hooks { beforeUp { ["tool"] {} } }
    snapshot = (offsite.snapshot) {
      saveWhile = "running"
      mounts { ["/var/lib/postgresql/data"] { volume = "db" } }
      secrets { ["db"] {} }
    }
  }
}
volumes { ["db"] {}; ["dump"] {}; ["backup-tools"] {} }
`, pg, repo, f.stack, f.env, image)
		if err := os.WriteFile(filepath.Join(f.root, "main.pkl"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		r := f.request()
		r.Recipe.Variables = map[string]string{}
		r.Timeout = 3 * time.Minute
		return r
	}
	sql := func(query string) string {
		t.Helper()
		return runEngine(t, f.env, "exec", f.name(), "psql", "-h", "127.0.0.1", "-U", "app", "-d", "app", "-tAc", query)
	}
	job := func(name string) {
		t.Helper()
		r := use(pg)
		r.Action, r.JobName, r.Timeout = host.Job, name, 0
		if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
			for job := range strings.FieldsSeq(runEngine(t, f.env, "ps", "-a", "--format", "{{.Names}}", "--filter", "name=dill-job-")) {
				t.Log(runEngine(t, f.env, "logs", job))
			}
			t.Fatal(name, err, failureDetail(err))
		}
	}
	f.succeed(use(pg))
	job("init")
	sql("create table notes(text text); insert into notes values ('kept')")
	f.succeed(use(pgOther))
	record := f.latest()
	sql("delete from notes; create table later(n int)")
	r := use(pg)
	r.Restore = map[string]string{"db": record.ID}
	r.Images = map[string]string{"db": record.ImageID}
	r.JobImages = map[string]string{"tool": runEngine(t, f.env, "image", "inspect", "--format", "{{.Id}}", resticImage)}
	f.succeed(r)
	if got := sql("select text from notes"); got != "kept" {
		t.Fatal("restored", got)
	}
	if got := sql("select to_regclass('later') is null"); got != "t" {
		t.Fatal("a table made after the snapshot is still there")
	}
	job("backup")
}
