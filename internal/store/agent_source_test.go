package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The mark holds until a person applied a plan that read what the agent wrote,
// or every file is again as it was before the first draft, whatever lies between.
func TestAgentUnseen(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFSStore(dir)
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
	unseen := func(want bool, why string) {
		t.Helper()
		// Asked of a new process, as after a restart.
		again, err := NewFSStore(dir)
		ok(err)
		if got, err := again.AgentUnseen("app"); err != nil || got != want {
			t.Fatalf("%s: unseen %v, %v", why, got, err)
		}
	}
	_, err = s.CreateFiles("app", "compose.pkl", map[string]string{"compose.pkl": "a", "other.pkl": "o"})
	ok(err)
	unseen(false, "a person's stack")

	one, none := SourceMark("a", true), SourceMark("", false)
	planned := time.Now()
	ok(s.MarkAgentSource("app", map[string]string{"compose.pkl": one, "new.pkl": none}))
	unseen(false, "marked, not written yet")
	write("compose.pkl", "agent one")
	unseen(true, "the first draft")
	write("new.pkl", "agent one")
	// A second one on top, and a person's edit, change nothing about that.
	ok(s.MarkAgentSource("app", map[string]string{"compose.pkl": SourceMark("agent one", true)}))
	write("compose.pkl", "agent two")
	unseen(true, "the second draft")
	write("compose.pkl", "agent one")
	unseen(true, "back to the first draft")
	write("compose.pkl", "a")
	unseen(true, "one file back")
	ok(s.DeleteFile("app", "new.pkl"))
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
	ok(s.MarkAgentSource("app", map[string]string{"compose.pkl": one}))
	ok(os.WriteFile(filepath.Join(dir, "stacks", "app", "meta.json"), []byte("{"), 0o600))
	if _, err := s.AgentUnseen("app"); err == nil {
		t.Fatal("unreadable metadata has an answer")
	}
	if _, err := s.AgentUnseen("gone"); err == nil {
		t.Fatal("a missing stack has an answer")
	}
}

// A stack made of a draft is never there without its mark.
func TestCreateAgentFiles(t *testing.T) {
	s, err := NewFSStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgentFiles("app", "compose.pkl", map[string]string{"compose.pkl": "a"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.AgentUnseen("app"); err != nil || !got {
		t.Fatal(got, err)
	}
}
