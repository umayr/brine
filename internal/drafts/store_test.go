package drafts

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umayr/brine/internal/store"
)

func draft(stack string) Draft {
	return Draft{Stack: stack, StackID: store.StackID(stack), Made: "made", Base: "base", Files: map[string]string{"compose.pkl": "\n"}, Author: "token:ci", AuthorID: "one", Maker: "ada"}
}

func save(t *testing.T, s *Store, d Draft) Draft {
	t.Helper()
	d, err := s.Save(d)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestDraftsArePrivateAndSurviveAReopen(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir)
	if live, damaged, err := s.List(); err != nil || len(live)+len(damaged) != 0 {
		t.Fatalf("%v %v %v", live, damaged, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, Folder)); err == nil {
		t.Fatal("reading made the folder")
	}
	d := save(t, s, draft("web"))
	if info, _ := os.Stat(filepath.Join(dir, Folder)); info.Mode().Perm() != 0o700 {
		t.Fatal(info.Mode())
	}
	if info, _ := os.Stat(s.path(d.ID)); info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode())
	}
	got, err := Open(dir).Get(d.ID)
	if err != nil || got.Digest() != d.Digest() || !got.Expires.Equal(d.Created.Add(Life)) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestDraftRules(t *testing.T) {
	s := Open(t.TempDir())
	big := strings.Repeat("x", MaxBytes+1)
	many := map[string]string{}
	for i := range MaxFiles + 1 {
		many["f"+string(rune('a'+i%26))+string(rune('a'+i/26))+".txt"] = ""
	}
	for name, files := range map[string]map[string]string{
		"none":            {},
		"too many":        many,
		"too large":       {"compose.pkl": big},
		"outside":         {"../compose.pkl": ""},
		"absolute":        {"/etc/passwd": ""},
		"backslash":       {`a\b.pkl`: ""},
		"metadata":        {"meta.json": "{}"},
		"hidden":          {".env": ""},
		"project":         {"PklProject": ""},
		"nested project":  {"a/PklProject": ""},
		"lock":            {"dill.lock": ""},
		"binary":          {"a.txt": "\x00"},
		"same but case":   {"a.txt": "", "A.txt": ""},
		"file and folder": {"conf": "", "conf/a.txt": ""},
	} {
		d := draft("web")
		d.Files = files
		var input *InputError
		if _, err := s.Save(d); !errors.As(err, &input) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d := draft("web")
	d.Note = "safe\u202eevil"
	if _, err := s.Save(d); err == nil {
		t.Error("a note that reorders text was kept")
	}
	d = Draft{Stack: "fresh", New: true, Files: map[string]string{"other.pkl": ""}, Author: "a", AuthorID: "one", Maker: "ada"}
	if _, err := s.Save(d); err == nil {
		t.Error("a new stack without its recipe was kept")
	}
	if live, _, _ := s.List(); len(live) != 0 {
		t.Fatalf("%d drafts were kept", len(live))
	}
}

func TestDraftLimits(t *testing.T) {
	s := Open(t.TempDir())
	for range MaxPerStack {
		save(t, s, draft("web"))
	}
	if _, err := s.Save(draft("web")); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	for range MaxPerAuthor - MaxPerStack {
		save(t, s, draft("other"))
	}
	if _, err := s.Save(draft("third")); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	d := draft("third")
	d.AuthorID = "two"
	save(t, s, d)
}

// What tokens save leaves people their room, and the other way round.
func TestPeoplesAndTokensDraftsAreCountedApart(t *testing.T) {
	s := Open(t.TempDir())
	proposed := func(who int, stack string) error {
		d := draft(stack)
		d.AuthorID = personPrefix + strconv.Itoa(who)
		d.Author, d.Maker = d.AuthorID, d.AuthorID
		_, err := s.Save(d)
		return err
	}
	for range MaxPerStack {
		save(t, s, draft("web"))
	}
	for i := range MaxPerStack {
		if err := proposed(i, "web"); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := proposed(MaxPerStack, "web"); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	for i := MaxPerStack; i < MaxDrafts; i++ {
		if err := proposed(i, "s"+strconv.Itoa(i)); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := proposed(MaxDrafts, "more"); !errors.Is(err, ErrFull) {
		t.Fatal(err)
	}
	save(t, s, draft("other"))
}

func TestAReplacedDraftKeepsItsEndAndItsAuthor(t *testing.T) {
	s := Open(t.TempDir())
	now := time.Now()
	s.now = func() time.Time { return now }
	d := save(t, s, draft("web"))
	now = now.Add(time.Hour)
	next := draft("web")
	next.ID, next.Files = d.ID, map[string]string{"compose.pkl": "\n\n"}
	got := save(t, s, next)
	if !got.Expires.Equal(d.Expires) || got.Digest() == d.Digest() {
		t.Fatalf("%+v", got)
	}
	for name, change := range map[string]func(*Draft){
		"author": func(d *Draft) { d.AuthorID = "two" },
		"stack":  func(d *Draft) { d.StackID = "other" },
		"gone":   func(d *Draft) { d.ID = strings.Repeat("0", 32) },
	} {
		other := next
		change(&other)
		if _, err := s.Save(other); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	now = now.Add(Life)
	if _, err := s.Get(d.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.path(d.ID)); err == nil {
		t.Fatal("an ended draft is still on disk")
	}
}

func TestOneAcceptWins(t *testing.T) {
	s := Open(t.TempDir())
	d := save(t, s, draft("web"))
	if err := s.Accept(d.ID, "other", nil); !errors.Is(err, ErrChanged) {
		t.Fatal(err)
	}
	failed := errors.New("not saved")
	if err := s.Accept(d.ID, d.Digest(), func(Draft) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	var saved, won atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if s.Accept(d.ID, d.Digest(), func(Draft) error { saved.Add(1); return nil }) == nil {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	if saved.Load() != 1 || won.Load() != 1 {
		t.Fatalf("saved %d, won %d", saved.Load(), won.Load())
	}
}

func TestDamagedDraftsAreNamedAndOnlyDiscarded(t *testing.T) {
	s := Open(t.TempDir())
	kept, bad, link := save(t, s, draft("web")), save(t, s, draft("web")), save(t, s, draft("web"))
	if err := os.WriteFile(s.path(bad.ID), []byte(`{"version":1,"later":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Remove(s.path(link.ID)), os.Symlink(s.path(kept.ID), s.path(link.ID))); err != nil {
		t.Fatal(err)
	}
	live, damaged, err := s.List()
	if err != nil || len(live) != 1 || len(damaged) != 2 {
		t.Fatalf("%d %v %v", len(live), damaged, err)
	}
	if err := s.Accept(bad.ID, bad.Digest(), nil); !errors.Is(err, ErrDamaged) {
		t.Fatal(err)
	}
	if err := errors.Join(s.Discard(bad.ID), s.Discard(link.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(kept.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.List(); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Save(draft("web")); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestForgetRemovesADeletedStacksDrafts(t *testing.T) {
	s := Open(t.TempDir())
	gone, kept := save(t, s, draft("web")), save(t, s, draft("other"))
	if err := s.Forget("web"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(gone.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.Get(kept.ID); err != nil {
		t.Fatal(err)
	}
}

// Waiting is kept between calls, and follows every change.
func TestWaitingFollowsEveryChange(t *testing.T) {
	s := Open(t.TempDir())
	names := func() string {
		t.Helper()
		live, damaged, err := s.Waiting()
		if err != nil || len(damaged) != 0 {
			t.Fatal(damaged, err)
		}
		var out []string
		for _, d := range live {
			out = append(out, d.Stack)
		}
		return strings.Join(out, " ")
	}
	save := func(stack string) Draft {
		t.Helper()
		d, err := s.Save(Draft{Stack: stack, New: true, Files: map[string]string{Entrypoint: "// x"}, Author: "a", AuthorID: "a", Maker: "ada"})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if names() != "" {
		t.Fatal(names())
	}
	one := save("one")
	if names() != "one" {
		t.Fatal(names())
	}
	two := save("two")
	if err := s.Discard(one.ID); err != nil || names() != "two" {
		t.Fatal(names(), err)
	}
	if err := s.Accept(two.ID, two.Digest(), func(Draft) error { return nil }); err != nil || names() != "" {
		t.Fatal(names(), err)
	}
	save("three")
	if names() != "three" {
		t.Fatal(names())
	}
	s.now = func() time.Time { return time.Now().Add(Life + time.Hour) }
	if names() != "" {
		t.Fatal("an ended draft still waits")
	}
}

// A stack's drafts go with its ID, whatever the stacks are named.
func TestDraftsAreForgottenByTheStacksID(t *testing.T) {
	s := Open(t.TempDir())
	for id, name := range map[store.StackID]string{"b": "a", "a": "b"} {
		d := Draft{Stack: name, StackID: id, Made: "made", Base: "base", Files: map[string]string{"compose.pkl": "\n"}, Author: "token:ci", AuthorID: "one", Maker: "ada"}
		if _, err := s.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Forget("b"); err != nil {
		t.Fatal(err)
	}
	if live, _, err := s.List(); err != nil || len(live) != 1 || live[0].StackID != "a" || live[0].Stack != "b" {
		t.Fatalf("%+v %v", live, err)
	}
}
