//go:build linux || darwin

package server

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/history"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

// gitDoes has the server run script, of the shell, before each of its own calls
// of Git, which it can tell by the words in $*. The calls of a push's throwaway
// repository have .push- in them.
func (f *pushFixture) gitDoes(script string) {
	f.t.Helper()
	real, err := exec.LookPath("git")
	testutil.OK(f.t, err)
	path := filepath.Join(f.t.TempDir(), "git")
	testutil.OK(f.t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\nexec "+real+" \"$@\"\n"), 0o700))
	f.s.Git.Binary = path
}

// pushHeld pushes dir and calls meanwhile while the server is about to run the
// Git call that pattern, of a case of the shell, matches. It returns what the
// push said.
func (f *pushFixture) pushHeld(dir, pattern string, meanwhile func()) (string, error) {
	f.t.Helper()
	held := f.t.TempDir()
	gate, armed := filepath.Join(held, "gate"), filepath.Join(held, "armed")
	testutil.OK(f.t, syscall.Mkfifo(gate, 0o600))
	testutil.OK(f.t, os.WriteFile(armed, nil, 0o600))
	f.gitDoes(`case "$*" in ` + pattern + `) if rm "` + armed + `" 2>/dev/null; then cat "` + gate + `" >/dev/null; fi ;; esac`)

	var out string
	var err error
	done := make(chan struct{})
	go func() {
		defer close(done)
		out, err = f.git(dir, f.ownerToken, "push")
	}()
	reached := make(chan *os.File)
	// Opening waits until the script reads.
	go func() {
		w, _ := os.OpenFile(gate, os.O_WRONLY, 0)
		reached <- w
	}()
	select {
	case w := <-reached:
		func() {
			defer w.Close()
			meanwhile()
		}()
	case <-done:
		if r, err := os.OpenFile(gate, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			defer r.Close()
		}
		(<-reached).Close()
		f.t.Fatalf("the push ended before Git ran %s: %v\n%s", pattern, err, out)
	}
	<-done
	return out, err
}

func (f *pushFixture) latest() history.Version {
	f.t.Helper()
	list, err := f.s.versions.List(f.t.Context(), mustStack(f.t, f.cloneFixture, "app"), 0, 1)
	if err != nil || len(list) != 1 {
		f.t.Fatal(list, err)
	}
	return list[0]
}

// lastEntry is the last line of the audit log of a change of a stack's files.
func (f *pushFixture) lastEntry() (line string) {
	f.t.Helper()
	f.s.audit.Flush()
	for l := range strings.Lines(auditFile(f.t, f.s)) {
		if strings.Contains(l, `"stack.update"`) {
			line = l
		}
	}
	return line
}

// changedPush is a clone with a change of notes.conf to push.
func changedPush(t *testing.T) *pushFixture {
	t.Helper()
	f := newPushFixture(t)
	f.write(f.clone, "notes.conf", "two\n")
	f.commit(f.clone, "A note")
	return f
}

func (f *pushFixture) outside(name, content string) {
	f.t.Helper()
	testutil.OK(f.t, os.WriteFile(filepath.Join(f.s.Config.DataDir, "stacks", "app", name), []byte(content), 0o600))
}

// A file written outside Brine while Git takes the objects over is not written
// over: the push is behind it.
func TestPushDoesNotWriteOverAnOutsideEdit(t *testing.T) {
	t.Parallel()
	f := changedPush(t)
	before := f.versions()
	out, err := f.pushHeld(f.clone, `*"pack-objects --revs"*`, func() { f.outside("notes.conf", "from outside\n") })
	if err == nil || !strings.Contains(out, "Brine has newer files than this push") || !strings.Contains(out, "Nothing was changed.") {
		t.Fatal(err, out)
	}
	if got := f.onDisk("notes.conf"); got != "from outside\n" || f.versions() != before {
		t.Fatalf("notes.conf is %q, %d versions", got, f.versions())
	}
	// The next fetch keeps it, and the push goes on top.
	f.gitOK(f.clone, f.ownerToken, "fetch", "--quiet")
	if f.versions() != before+1 {
		t.Fatal("the edit is in no version")
	}
}

// The history is not held while Git works on what a client sent, so a save in
// the browser then is kept, with who made it.
func TestSaveWhileAPushIsReceived(t *testing.T) {
	t.Parallel()
	for name, pattern := range map[string]string{
		"received": `*.push-*receive-pack*`,
		"measured": `*.push-*rev-list*`,
		"listed":   `*.push-*ls-tree*`,
		"read":     `*.push-*cat-file*--batch=*`,
		"compared": `*.push-*" log -z "*`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := changedPush(t)
			before := f.newest()
			var saved history.Version
			out, err := f.pushHeld(f.clone, pattern, func() {
				began := time.Now()
				f.save("local/app", recipe("nginx:3"))
				// A save that waits for the history gives up after 3 s.
				if took := time.Since(began); took > 2500*time.Millisecond {
					t.Error("the save waited", took)
				}
				saved = f.latest()
			})
			if err == nil || !strings.Contains(out, "Brine has newer files than this push") {
				t.Fatal(err, out)
			}
			if saved.Number != before+1 || saved.How != history.Browser || saved.By == "" || f.latest().Number != saved.Number {
				t.Fatalf("the save during the push is %+v", saved)
			}
		})
	}
}

func TestVersionsClearedWhileAPushIsReceived(t *testing.T) {
	t.Parallel()
	for name, pattern := range map[string]string{
		"before it is received": `*.push-*receive-pack*`,
		"before it is listed":   `*.push-*ls-tree*`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := changedPush(t)
			files := f.files()
			out, err := f.pushHeld(f.clone, pattern, func() {
				testutil.OK(t, f.s.versions.Clear(t.Context(), mustStack(t, f.cloneFixture, "app")))
			})
			if err == nil || !strings.Contains(out, "the versions were cleared while the push was received: push again") ||
				!strings.Contains(out, "Nothing was changed.") || strings.Contains(out, f.s.Config.DataDir) {
				t.Fatal(err, out)
			}
			if got := f.files(); got["notes.conf"] != files["notes.conf"] {
				t.Fatalf("changed: %q", got)
			}
		})
	}
}

// Folders without files print nothing in a listing of files, and Git walks a
// folder as often as a tree holds it.
func TestPushOfEmptyFolders(t *testing.T) {
	t.Parallel()
	// tree writes a tree of entries, each a line as git ls-tree prints them.
	tree := func(f *pushFixture, entries ...string) string {
		cmd := exec.Command("git", "mktree")
		cmd.Dir, cmd.Stdin = f.clone, strings.NewReader(strings.Join(entries, "\n"))
		out, err := cmd.Output()
		testutil.OK(t, err)
		return strings.TrimSpace(string(out))
	}
	folders := func(f *pushFixture, of string, n int) string {
		entries := make([]string, n)
		for i := range entries {
			entries[i] = "040000 tree " + of + "\td" + strconv.Itoa(i)
		}
		return tree(f, entries...)
	}
	with := func(f *pushFixture, folder string) {
		entries := strings.Split(strings.TrimSpace(f.gitOK(f.clone, "", "ls-tree", "HEAD")), "\n")
		whole := tree(f, append(entries, "040000 tree "+folder+"\tx")...)
		commit := f.gitOK(f.clone, "", "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit-tree", "-p", "HEAD", "-m", "Folders", whole)
		f.run(f.clone, "reset", "--quiet", "--soft", strings.TrimSpace(commit))
	}
	t.Run("many", func(t *testing.T) {
		f := newPushFixture(t)
		with(f, folders(f, tree(f), 200))
		f.refused(f.clone, nil, "a stack has at most 128 folders")
	})
	t.Run("in an earlier commit, without end", func(t *testing.T) {
		f := newPushFixture(t)
		endless := tree(f)
		for range 8 {
			endless = folders(f, endless, 10)
		}
		was := strings.TrimSpace(f.gitOK(f.clone, "", "rev-parse", "HEAD^{tree}"))
		with(f, endless)
		last := f.gitOK(f.clone, "", "-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit-tree", "-p", "HEAD", "-m", "Gone", was)
		f.run(f.clone, "reset", "--quiet", "--soft", strings.TrimSpace(last))
		began := time.Now()
		f.refused(f.clone, nil, "the push holds too many folders to read")
		if took := time.Since(began); took > 30*time.Second {
			t.Error("it took", took)
		}
	})
}

// Where saved files cannot be put back, or only some of them were saved, that is
// what is said, and the log does not say refused.
func TestPushThatCannotBePutBack(t *testing.T) {
	t.Parallel()
	said := func(t *testing.T, f *pushFixture, out string, err error, words string) {
		t.Helper()
		if err == nil || !strings.Contains(out, words) || strings.Contains(out, "Nothing was changed.") {
			t.Fatal(err, out)
		}
		if line := f.lastEntry(); !strings.Contains(line, `"invalid"`) || strings.Contains(line, `"refused"`) {
			t.Error("recorded as", line)
		}
	}
	// failRecord has the version not recorded, after script of the shell.
	failRecord := func(f *pushFixture, script string) {
		f.gitDoes(`case "$*" in *.push-*) ;; *"update-ref refs/heads/main"*) ` + script + `; exit 1 ;; esac`)
	}
	push := func(f *pushFixture) (string, error) { return f.git(f.clone, f.ownerToken, "push") }
	// failWrites has the store refuse every change of a stack once failing says so.
	failWrites := func(f *pushFixture, failing func() bool) {
		f.s.Stacks.SetMetadataObserver(func(store.MetadataChange) (store.MetadataCommit, error) {
			if failing() {
				return store.MetadataCommit{}, errors.New("made-up failure")
			}
			return store.MetadataCommit{Done: func(error) {}}, nil
		})
	}

	t.Run("writing them back fails", func(t *testing.T) {
		t.Parallel()
		f := changedPush(t)
		marker := filepath.Join(t.TempDir(), "failed")
		failRecord(f, `: > "`+marker+`"`)
		failWrites(f, func() bool {
			_, err := os.Stat(marker)
			return err == nil
		})
		out, err := push(f)
		said(t, f, out, err, "the files could not be put back")
		if got := f.onDisk("notes.conf"); got != "two\n" {
			t.Fatalf("notes.conf is %q", got)
		}
	})
	t.Run("they were changed outside meanwhile", func(t *testing.T) {
		t.Parallel()
		f := changedPush(t)
		failRecord(f, `echo outside > "`+filepath.Join(f.s.Config.DataDir, "stacks", "app", "notes.conf")+`"`)
		out, err := push(f)
		said(t, f, out, err, "the files could not be put back")
		if got := f.onDisk("notes.conf"); got != "outside\n" {
			t.Fatalf("notes.conf is %q", got)
		}
	})
	t.Run("only some are saved", func(t *testing.T) {
		t.Parallel()
		f := newPushFixture(t)
		f.write(f.clone, "notes.conf", "two\n")
		f.write(f.clone, "compose.pkl", recipe("nginx:2"))
		f.commit(f.clone, "Both")
		var began atomic.Bool
		failWrites(f, func() bool {
			if f.onDisk("notes.conf") == "two\n" {
				began.Store(true)
			}
			return began.Load()
		})
		out, err := push(f)
		said(t, f, out, err, "only some of the files were saved")
	})
}

// A recorded file that is missing stops a fetch and a push, which say that
// Restore puts it right, and Restore does.
func TestRestoreWhereRecordedFilesAreMissing(t *testing.T) {
	t.Parallel()
	for name, back := range map[string]bool{"a version that has them": true, "a version without them": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newPushFixture(t)
			without := f.newest()
			f.write(f.clone, "conf/site.conf", "listen 80\n")
			f.commit(f.clone, "Add a file")
			f.gitOK(f.clone, f.ownerToken, "push")
			with := f.newest()
			f.write(f.clone, "notes.conf", "unpushed\n")
			f.commit(f.clone, "A note")

			dir := filepath.Join(f.s.Config.DataDir, "stacks", "app")
			testutil.OK(t, os.RemoveAll(filepath.Join(dir, "conf")))
			f.outside("notes.conf", "changed outside\n")
			for _, args := range [][]string{{"fetch"}, {"push"}} {
				out, err := f.git(f.clone, f.ownerToken, args...)
				if err == nil || !strings.Contains(out, "Restore a version on the History tab of the stack to put it right") {
					t.Fatal(args, err, out)
				}
			}
			if page := f.page("/web/stacks/local/app/host/history"); !strings.Contains(page, "Restore puts it right.") {
				t.Error("History does not say that Restore helps:", page)
			}

			version := with
			if !back {
				// The first version has notes.conf, and no conf/site.conf.
				version = without
			}
			review := f.page("/stacks/local/app/restore?version=" + strconv.Itoa(version))
			if !strings.Contains(review, `id="restore-missing"`) || !strings.Contains(review, "conf/site.conf") {
				t.Fatal("the review does not name what is missing:", review)
			}
			f.restore(version)
			files := f.files()
			if got, ok := files["conf/site.conf"]; ok != back || back && got != "listen 80\n" || files["notes.conf"] != "one\n" {
				t.Fatalf("restored %q", files)
			}
			// What there was is a version before the restored one.
			_, kept, err := f.s.versions.Read(t.Context(), mustStack(t, f.cloneFixture, "app"), with+1)
			testutil.OK(t, err)
			if _, has := kept["conf/site.conf"]; has || string(kept["notes.conf"].Content) != "changed outside\n" {
				t.Fatalf("kept %v", kept)
			}
			f.gitOK(f.clone, f.ownerToken, "fetch", "--quiet")
		})
	}
}

// The plan of git push -o plan is not one of the limited number of clones and
// pushes.
func TestPushPlanningHoldsNoPlace(t *testing.T) {
	t.Parallel()
	f := changedPush(t)
	planning, release := make(chan struct{}), make(chan struct{})
	f.host.Answer = func(*agentapi.DeployRequest) []*agentapi.PlannedChange {
		close(planning)
		<-release
		return nil
	}
	pushed := make(chan string)
	go func() {
		out, _ := f.git(f.clone, f.ownerToken, "push", "-o", "plan")
		pushed <- out
	}()
	select {
	case <-planning:
	case out := <-pushed:
		t.Fatal("no plan:", out)
	}
	defer func() {
		close(release)
		if out := <-pushed; !strings.Contains(out, "Plan: ") {
			t.Error(out)
		}
	}()

	// Seven who send nothing hold a place each: the server has begun to read
	// them once it says to continue.
	for range 7 {
		body, send := io.Pipe()
		t.Cleanup(func() { _ = send.CloseWithError(errors.New("over")) })
		reading := make(chan struct{})
		ctx := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{Got100Continue: func() { close(reading) }})
		r, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url+"/git/local/app.git/git-receive-pack", body)
		testutil.OK(t, err)
		r.SetBasicAuth("anyone", f.ownerToken)
		r.Header.Set("Content-Type", receivePackType)
		r.Header.Set("Expect", "100-continue")
		transport := &http.Transport{ExpectContinueTimeout: time.Minute}
		go func() {
			if res, err := transport.RoundTrip(r); err == nil {
				res.Body.Close()
			}
		}()
		select {
		case <-reading:
		case <-time.After(30 * time.Second):
			t.Fatal("the request was not read")
		}
	}
	if code, _, said := f.ask(http.MethodGet, "/git/local/app.git/info/refs?service=git-upload-pack", f.ownerToken, nil, nil); code != http.StatusOK {
		t.Fatal(code, said)
	}
}

// A small push can unpack to more than the machine has. Git is refused the
// memory for it while it receives, before anything of it is looked at.
func TestPushThatUnpacksToTooMuch(t *testing.T) {
	t.Parallel()
	f := newPushFixture(t)
	// Two that are nearly alike are sent as one and what differs.
	big := strings.Repeat("a", 40<<20)
	f.write(f.clone, "one.bin", big)
	f.write(f.clone, "two.bin", "b"+big)
	f.commit(f.clone, "Add them")
	testutil.OK(t, os.Remove(filepath.Join(f.clone, "one.bin")))
	testutil.OK(t, os.Remove(filepath.Join(f.clone, "two.bin")))
	f.commit(f.clone, "Take them away")
	looked := filepath.Join(t.TempDir(), "looked")
	f.gitDoes(`case "$*" in *.push-*rev-list*) : > "` + looked + `" ;; esac`)
	f.refused(f.clone, nil, "a stack keeps at most 128 files and 4 MiB of source")
	if _, err := os.Stat(looked); !errors.Is(err, os.ErrNotExist) {
		t.Error("Git unpacked it", err)
	}
}
