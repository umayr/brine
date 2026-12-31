package hidden_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/hidden"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

var now = time.Date(2027, 1, 4, 9, 30, 0, 0, time.UTC)

func container(id, state, status string) engine.ContainerInfo {
	return engine.ContainerInfo{ID: id, Name: "web-" + id, Stack: "web", State: state, Status: status}
}

func crashed(id string) engine.ContainerInfo {
	return container(id, "exited", "Exited (1) 12 minutes ago")
}
func looping(id string) engine.ContainerInfo {
	return container(id, "restarting", "Restarting (1) 2 seconds ago")
}

// said is what a stack's containers say, as a message.
func said(t *testing.T, stack store.StackID, containers ...engine.ContainerInfo) hidden.Message {
	t.Helper()
	got := findings.Judge(findings.Facts{StacksRead: findings.Done, Stacks: []*store.Stack{{ID: stack, Name: "web"}},
		ContainersRead: findings.Done, Containers: containers}, now).Findings
	if len(got) != 1 {
		t.Fatalf("findings: %+v", got)
	}
	return message(got[0])
}

func message(f findings.Finding) hidden.Message {
	return hidden.Message{Identity: f.Identity(), Severity: f.Severity, Occurrence: f.Occurrence}
}

func opened(t *testing.T) (*hidden.Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), hidden.File)
	return hidden.Open(path), path
}

func hide(t *testing.T, s *hidden.Store, until time.Time, m ...hidden.Message) []string {
	t.Helper()
	ids, err := s.Hide(m, "owner", until, now)
	testutil.OK(t, err)
	return ids
}

func TestWhatIsCovered(t *testing.T) {
	t.Parallel()
	covered := func(s *hidden.Store, m hidden.Message, at time.Time) bool { return len(s.Covering(m, at)) > 0 }

	s, _ := opened(t)
	hide(t, s, time.Time{}, said(t, "a", crashed("1")))
	for name, c := range map[string]struct {
		m    hidden.Message
		want bool
	}{
		"the same":                            {said(t, "a", crashed("1")), true},
		"the same, looping":                   {said(t, "a", looping("1")), true},
		"another container":                   {said(t, "a", crashed("2")), false},
		"one more down":                       {said(t, "a", crashed("1"), crashed("2")), false},
		"a stack of the same name made again": {said(t, "b", crashed("1")), false},
	} {
		if got := covered(s, c.m, now.Add(100*time.Hour)); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}

	s, _ = opened(t)
	hide(t, s, time.Time{}, said(t, "a", crashed("1"), looping("2")))
	if !covered(s, said(t, "a", crashed("1")), now) {
		t.Error("one fewer down shows it again")
	}
	if !covered(s, said(t, "a", looping("2")), now) {
		t.Error("the other one fewer shows it again")
	}

	// What goes on as another thing for the same container is new.
	s, _ = opened(t)
	unhealthy := "unhealthy"
	sick := container("1", "running", "Up 2 minutes (unhealthy)")
	sick.HealthStatus = &unhealthy
	hide(t, s, time.Time{}, said(t, "a", sick))
	if covered(s, said(t, "a", crashed("1")), now) {
		t.Error("an unhealthy one that crashed stays hidden")
	}

	run := func(request string, severity findings.Severity) hidden.Message {
		return hidden.Message{Identity: findings.Identity{Kind: findings.DeployFailed, Stack: "a"}, Severity: severity, Occurrence: []string{request}}
	}
	s, _ = opened(t)
	hide(t, s, now.Add(time.Hour), run("r1", findings.Warn))
	switch {
	case !covered(s, run("r1", findings.Warn), now.Add(59*time.Minute)):
		t.Error("shown before its time")
	case covered(s, run("r1", findings.Warn), now.Add(time.Hour)):
		t.Error("hidden after its time")
	case covered(s, run("r2", findings.Warn), now):
		t.Error("a new run is hidden")
	case covered(s, run("r1", findings.Unknown), now), covered(s, run("r1", findings.Err), now):
		t.Error("a worse one is hidden")
	}
	s, _ = opened(t)
	hide(t, s, time.Time{}, run("r1", findings.Err))
	if !covered(s, run("r1", findings.Warn), now) {
		t.Error("a better one is shown")
	}

	// Two of one thing are kept beside each other.
	s, _ = opened(t)
	hide(t, s, time.Time{}, run("deploy", findings.Err))
	hide(t, s, time.Time{}, run("save", findings.Err))
	if !covered(s, run("deploy", findings.Err), now) || !covered(s, run("save", findings.Err), now) {
		t.Error("hiding one showed the other:", s.Records())
	}
}

func TestSavedShownAndReadAgain(t *testing.T) {
	t.Parallel()
	s, path := opened(t)
	m := said(t, "a", crashed("1"))
	ids := hide(t, s, time.Time{}, m)
	info, err := os.Stat(path)
	testutil.OK(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Error("mode", info.Mode())
	}
	again := hidden.Open(path)
	if got := again.Covering(m, now); len(got) != 1 || got[0].By != "owner" || !got[0].At.Equal(now) {
		t.Fatalf("after a restart: %+v", got)
	}
	testutil.OK(t, again.Show(ids))
	if len(hidden.Open(path).Covering(m, now)) != 0 {
		t.Error("still hidden")
	}
}

func TestAFileThatCannotBeUsedHidesNothingAndIsKept(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"not JSON": "{", "another version": `{"version":2,"hidden":[]}`, "a field it does not know": `{"version":1,"hidden":[],"x":1}`,
		"a record of nothing": `{"version":1,"hidden":[{}]}`,
	} {
		path := filepath.Join(t.TempDir(), hidden.File)
		testutil.OK(t, os.WriteFile(path, []byte(content), 0o600))
		s := hidden.Open(path)
		if !s.Unreadable() || len(s.Records()) != 0 {
			t.Errorf("%s: read", name)
		}
		if _, err := s.Hide([]hidden.Message{said(t, "a", crashed("1"))}, "owner", time.Time{}, now); !errors.Is(err, hidden.ErrUnreadable) {
			t.Errorf("%s: hide: %v", name, err)
		}
		if err := s.Show([]string{"x"}); !errors.Is(err, hidden.ErrUnreadable) {
			t.Errorf("%s: show: %v", name, err)
		}
		testutil.OK(t, s.Forget(now, func(hidden.Record) bool { return true }))
		if got, err := os.ReadFile(path); err != nil || string(got) != content {
			t.Errorf("%s: written over: %q %v", name, got, err)
		}
		// Removing it starts over, with no restart.
		testutil.OK(t, os.Remove(path))
		if s.Unreadable() {
			t.Errorf("%s: still unreadable", name)
		}
	}
	// One that others may write is not Brine's own.
	path := filepath.Join(t.TempDir(), hidden.File)
	testutil.OK(t, os.WriteFile(path, []byte(`{"version":1,"hidden":[]}`), 0o600))
	testutil.OK(t, os.Chmod(path, 0o666))
	if !hidden.Open(path).Unreadable() {
		t.Error("a file others may write was read")
	}
	var none *hidden.Store
	if none.Unreadable() || len(none.Records()) != 0 || len(none.Covering(hidden.Message{}, now)) != 0 {
		t.Error("no store hides something")
	}
}

func TestTheFileIsBounded(t *testing.T) {
	t.Parallel()
	s, _ := opened(t)
	var err error
	var ids []string
	for i := 0; err == nil; i++ {
		var some []string
		some, err = s.Hide([]hidden.Message{{Identity: findings.Identity{Kind: findings.DiskFull, Host: fmt.Sprint("h", i)}, Severity: findings.Err}}, "owner", time.Time{}, now)
		ids = append(ids, some...)
		if i > 1000 {
			t.Fatal("no end")
		}
	}
	if !errors.Is(err, hidden.ErrFull) || s.Unreadable() {
		t.Fatal(err)
	}
	testutil.OK(t, s.Show(ids[:1]))
}

func TestForgetting(t *testing.T) {
	t.Parallel()
	s, path := opened(t)
	crash := said(t, "a", crashed("1"))
	run := hidden.Message{Identity: findings.Identity{Kind: findings.DeployFailed, Stack: "a"}, Severity: findings.Err, Occurrence: []string{"r1"}}
	hide(t, s, time.Time{}, crash, run)
	written := func() time.Time {
		info, err := os.Stat(path)
		testutil.OK(t, err)
		return info.ModTime()
	}
	past := now.Add(-time.Hour)
	testutil.OK(t, os.Chtimes(path, past, past))

	testutil.OK(t, s.Forget(now, func(hidden.Record) bool { return false }))
	if !written().Equal(past) {
		t.Error("written although nothing changed")
	}
	mended := func(hidden.Record) bool { return true }
	testutil.OK(t, s.Forget(now, mended))
	if len(s.Covering(run, now)) != 0 {
		t.Error("a mended run stays hidden")
	}
	// Containers that loop say nothing for a moment each time.
	if len(s.Covering(crash, now)) != 1 {
		t.Fatal("a crash was forgotten at once")
	}
	testutil.OK(t, s.Forget(now.Add(5*time.Minute), func(hidden.Record) bool { return false }))
	testutil.OK(t, s.Forget(now.Add(20*time.Minute), mended))
	if len(s.Covering(crash, now)) != 1 {
		t.Fatal("forgotten although it was there between")
	}
	testutil.OK(t, s.Forget(now.Add(31*time.Minute), mended))
	if len(s.Records()) != 0 {
		t.Error("still hidden:", s.Records())
	}

	hide(t, s, now.Add(time.Hour), run)
	testutil.OK(t, s.Forget(now.Add(time.Hour), func(hidden.Record) bool { return false }))
	if len(s.Records()) != 0 {
		t.Error("kept past its time:", s.Records())
	}
}

func TestHidingAtOnce(t *testing.T) {
	t.Parallel()
	s, path := opened(t)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			m := hidden.Message{Identity: findings.Identity{Kind: findings.DiskFull, Host: fmt.Sprint("h", i)}, Severity: findings.Err}
			ids, err := s.Hide([]hidden.Message{m}, "owner", time.Time{}, now)
			if err != nil {
				t.Error(err)
			}
			s.Covering(m, now)
			if i%2 == 0 {
				testutil.OK(t, s.Show(ids))
			}
			testutil.OK(t, s.Forget(now, func(hidden.Record) bool { return false }))
		})
	}
	wg.Wait()
	if got := hidden.Open(path).Records(); len(got) != 10 {
		t.Error(len(got), "want 10")
	}
}
