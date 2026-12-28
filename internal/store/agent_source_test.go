package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The mark holds until a person's apply of what the agent wrote succeeded, or the
// whole source is again as it was before the first draft, whatever lies between.
func TestAgentUnseen(t *testing.T) {
	dir := t.TempDir()
	s, err := newNameStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, text string) { t.Helper(); ok(s.WriteFile("app", name, text)) }
	mark := func() {
		t.Helper()
		before, err := s.SourceDigest("app")
		ok(err)
		ok(s.MarkAgentSource("app", before))
	}
	unseen := func(want bool, why string) {
		t.Helper()
		// Asked of a new process, as after a restart.
		again, err := newNameStore(dir)
		ok(err)
		if got, err := again.AgentUnseen("app"); err != nil || got != want {
			t.Fatalf("%s: unseen %v, %v", why, got, err)
		}
	}
	_, err = s.CreateFiles("", "app", "compose.pkl", map[string]string{"compose.pkl": "a", "other.pkl": "o"})
	ok(err)
	unseen(false, "a person's stack")

	planned := time.Now()
	mark()
	unseen(false, "marked, not written yet")
	write("new.pkl", "agent one")
	unseen(true, "the first draft")
	// A second one on top, and a person's edit, change nothing about that.
	mark()
	write("compose.pkl", "agent two")
	unseen(true, "the second draft")
	write("compose.pkl", "a")
	unseen(true, "one file back")
	// Nor does what the agent wrote under another name.
	write("moved.pkl", "agent one")
	ok(s.DeleteFile("app", "new.pkl"))
	unseen(true, "its file moved")
	ok(s.SetEntrypoint("app", "moved.pkl"))
	ok(s.DeleteFile("app", "compose.pkl"))
	unseen(true, "its file is the entrypoint")
	write("compose.pkl", "a")
	ok(s.SetEntrypoint("app", "compose.pkl"))
	ok(s.DeleteFile("app", "moved.pkl"))
	unseen(false, "a person put everything back")
	write("compose.pkl", "agent two")
	unseen(true, "the agent's text again")

	ok(s.AgentSourceSeen("app", planned))
	unseen(true, "an earlier plan was applied")
	ok(s.AgentSourceSeen("app", time.Now().Add(time.Second)))
	unseen(false, "its plan was applied")
	write("compose.pkl", "a person's")
	unseen(false, "a person's edit after that")

	// What cannot be read is not taken for seen.
	mark()
	ok(os.WriteFile(filepath.Join(dir, "stacks", "app", "meta.json"), []byte("{"), 0o600))
	if _, err := s.AgentUnseen("app"); err == nil {
		t.Fatal("unreadable metadata has an answer")
	}
	if _, err := s.AgentUnseen("gone"); err == nil {
		t.Fatal("a missing stack has an answer")
	}
}

// An apply that ends while a draft is being saved ends no hold of that draft.
func TestAgentSourceSeenWhileADraftIsSaved(t *testing.T) {
	s, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create("app", "a"); err != nil {
		t.Fatal(err)
	}
	before, err := s.SourceDigest("app")
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() error{
		func() error { return s.MarkAgentSource("app", before) },
		func() error { return s.WriteFile("app", "compose.pkl", "agent") },
		func() error { return s.AgentSourceSeen("app", time.Now().Add(time.Millisecond)) },
		func() error { time.Sleep(2 * time.Millisecond); return s.MarkAgentSource("app", before) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.AgentUnseen("app"); err != nil || !got {
		t.Fatal(got, err)
	}
}

// A stack made of a draft is never there without its mark.
func TestCreateAgentFiles(t *testing.T) {
	s, err := newNameStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgentFiles("", "app", "compose.pkl", map[string]string{"compose.pkl": "a"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.AgentUnseen("app"); err != nil || !got {
		t.Fatal(got, err)
	}
}
