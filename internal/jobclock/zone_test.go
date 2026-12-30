package jobclock

import (
	"bytes"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umayr/brine/internal/settingsfile"
	"github.com/umayr/brine/internal/testutil"
)

func counts(t *testing.T, s *Setting, name string, from From) {
	t.Helper()
	got, source, err := s.Zone()
	if err != nil || got != name || source != from {
		t.Errorf("%q from %q, %v, want %q from %q", got, source, err, name, from)
	}
}

func TestTheZoneThatCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), ZoneFile)
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(os.Stderr)

	counts(t, OpenZone(path, "", false), "UTC", FromNone)
	counts(t, OpenZone(path, "Europe/Berlin", true), "Europe/Berlin", FromContainer)
	if said.Len() != 0 {
		t.Error("logged", said.String())
	}
	counts(t, OpenZone(path, "Mars/Olympus", true), "UTC", FromNone)
	if n := strings.Count(said.String(), "Mars/Olympus"); n != 1 {
		t.Error("an unknown TZ was logged", n, "times")
	}

	s := OpenZone(path, "Europe/Berlin", true)
	if err := s.Set("Nowhere"); !errors.Is(err, ErrZone) {
		t.Fatal(err)
	}
	testutil.OK(t, s.Set("Asia/Karachi"))
	counts(t, s, "Asia/Karachi", FromSettings)
	counts(t, OpenZone(path, "America/Toronto", true), "Asia/Karachi", FromSettings)
	// Clearing goes back to the next in order.
	testutil.OK(t, s.Clear())
	counts(t, s, "Europe/Berlin", FromContainer)
	counts(t, OpenZone(path, "", false), "UTC", FromNone)
}

// What the settings file names counts before what is saved, readable or not, and
// is not written over it.
func TestTheZoneOfTheSettingsFile(t *testing.T) {
	t.Parallel()
	for _, saved := range []string{`{"version":1,"zone":"Asia/Karachi"}`, "{"} {
		path := filepath.Join(t.TempDir(), ZoneFile)
		testutil.OK(t, os.WriteFile(path, []byte(saved), 0o600))
		s := OpenZone(path, "Europe/Berlin", true)
		if err := s.Fix("Nowhere"); !errors.Is(err, ErrZone) {
			t.Error(err)
		}
		testutil.OK(t, s.Fix("America/Toronto"))
		for name, err := range map[string]error{"set": s.Set("Europe/Paris"), "clear": s.Clear()} {
			if !errors.Is(err, settingsfile.ErrSet) {
				t.Errorf("%s: %v", name, err)
			}
		}
		counts(t, s, "America/Toronto", FromFile)
		if now, err := os.ReadFile(path); err != nil || string(now) != saved {
			t.Errorf("%q was saved, %v", now, err)
		}
	}
}

// A saved zone that cannot be read is not passed over for TZ.
func TestAZoneThatCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, content := range []string{"{", `{"version":1,"zone":"Nowhere"}`, `{"version":2,"zone":""}`} {
		path := filepath.Join(t.TempDir(), ZoneFile)
		testutil.OK(t, os.WriteFile(path, []byte(content), 0o600))
		s := OpenZone(path, "Europe/Berlin", true)
		if name, _, err := s.Zone(); !errors.Is(err, ErrZoneUnread) || name != "" {
			t.Errorf("%s: %q %v", content, name, err)
		}
		// An owner who saves it again replaces it.
		testutil.OK(t, s.Clear())
		counts(t, s, "Europe/Berlin", FromContainer)
	}
}
