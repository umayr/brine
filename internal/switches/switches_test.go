package switches

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWhichValueCounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), File)
	s := Open(path, Start{On: map[Name]Set[bool]{Console: {Is: true, By: ByFile}}})
	for name, on := range map[Name]bool{Webhooks: true, MetricsHistory: true, Backup: true, Metrics: false, Console: true} {
		if s.On(name) != on {
			t.Errorf("%s from the start: %v", name, !on)
		}
	}
	if err := s.Turn(Console, false); !errors.Is(err, ErrFixed) || !s.On(Console) {
		t.Fatal("what the file sets was changed:", err)
	}
	changed := s.Changed()
	if err := s.Turn(Webhooks, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("nobody was told")
	}
	hour, keep := time.Hour, 3
	if err := s.SaveBackup(nil, &hour, &keep); err != nil {
		t.Fatal(err)
	}
	s = Open(path, Start{})
	if now := s.Schedule(); s.On(Webhooks) || now.Every != hour || now.Keep != 3 || s.Retain() != 3 {
		t.Fatalf("after a restart: %v %+v", s.On(Webhooks), now)
	}
	// An option wins over what was saved.
	s = Open(path, Start{On: map[Name]Set[bool]{Webhooks: {Is: true, By: ByOption}}, Every: Set[Every]{Is: 0, By: ByOption}})
	if !s.On(Webhooks) || s.Schedule().Every != 0 || s.Schedule().Keep != 3 {
		t.Fatalf("with options: %+v", s.Schedule())
	}
}

func TestScheduleThatCannotBeSaved(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), File), Start{Manual: true})
	if s.Schedule() != (Schedule{Keep: DefaultKeep}) {
		t.Fatalf("%+v", s.Schedule())
	}
	second, none, many := time.Second, 0, MaxKeep+1
	for _, err := range []error{s.SaveBackup(nil, &second, nil), s.SaveBackup(nil, nil, &none), s.SaveBackup(nil, nil, &many)} {
		if !errors.Is(err, ErrInvalid) {
			t.Error(err)
		}
	}
}

func TestWithoutSignIn(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), File), Start{NoAuth: true})
	for _, name := range []Name{Webhooks, Backup, Metrics, Console} {
		if s.On(name) || !errors.Is(s.Turn(name, true), ErrFixed) {
			t.Error(name, "can be on without sign-in")
		}
	}
	if !s.On(MetricsHistory) {
		t.Error("history needs no sign-in")
	}
}

func TestAFileThatCannotBeUsedIsNeverPermission(t *testing.T) {
	for name, content := range map[string]string{
		"not JSON":                      "{",
		"unknown field":                 `{"version":1,"more":true}`,
		"another version":               `{"version":2,"console":true,"metrics":true}`,
		"a number to keep that is none": `{"version":1,"backupKeep":0,"console":true}`,
		"others may write it":           `{"version":1,"console":true,"metrics":true}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), File)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if name == "others may write it" {
				if err := os.Chmod(path, 0o666); err != nil {
					t.Fatal(err)
				}
			}
			s := Open(path, Start{})
			if s.Damaged() == nil || s.On(Console) || s.On(Metrics) || s.On(Webhooks) || !s.On(Backup) || s.Retain() < 1<<30 {
				t.Fatalf("damaged %v, retain %d", s.Damaged(), s.Retain())
			}
			// Saving replaces it, and turns nothing else on.
			if err := s.Turn(MetricsHistory, false); err != nil {
				t.Fatal(err)
			}
			s = Open(path, Start{})
			if s.Damaged() != nil || s.On(Console) || s.On(Metrics) || s.On(Webhooks) || s.Retain() != DefaultKeep {
				t.Fatal("after saving:", s.Damaged())
			}
		})
	}
}

func TestASaveThatFailsChangesNothing(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "gone", File), Start{})
	if err := s.Turn(Console, true); err == nil || s.On(Console) {
		t.Fatal("on without being saved", err)
	}
}
