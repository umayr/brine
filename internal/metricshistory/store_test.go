package metricshistory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openTest(t *testing.T, maxPages int) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), FileName)
	s, err := Open(path, maxPages)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func sample(at time.Time, cpu float64) Sample {
	return Sample{At: at, CPU: new(cpu), Load: new(0.5), MemoryTotal: new(uint64(1000)), MemoryAvailable: new(uint64(250)), DiskTotal: new(uint64(200)), DiskAvailable: new(uint64(150))}
}

func TestReadAveragesStepsAndLeavesGapsUnrecorded(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.Record("aa00aa00aa00aa00", sample(from.Add(10*time.Second), 0.2))
	s.Record("aa00aa00aa00aa00", sample(from.Add(40*time.Second), 0.4))
	s.Record("aa00aa00aa00aa00", sample(from.Add(3*time.Minute), 0.9))
	s.Record("bb00bb00bb00bb00", sample(from.Add(time.Minute), 1))
	points, err := s.Read(context.Background(), "aa00aa00aa00aa00", from, from.Add(4*time.Minute), time.Minute)
	if err != nil || len(points) != 4 {
		t.Fatalf("%v %d", err, len(points))
	}
	if p := points[0]; p.CPU == nil || *p.CPU < 0.299 || *p.CPU > 0.301 || *p.Memory != 0.75 || *p.Disk != 0.25 {
		t.Fatalf("first step %+v", p)
	}
	// Another host's sample is not this host's, and no sample is no reading,
	// not zero: 140 s between samples is at least one not recorded.
	for _, p := range points[1:3] {
		if p.CPU != nil || p.Memory != nil || p.Disk != nil {
			t.Fatalf("a gap read as a value: %+v", p)
		}
	}
	if !points[3].Start.Equal(from.Add(3*time.Minute)) || *points[3].CPU != 0.9 {
		t.Fatalf("fourth step %+v", points[3])
	}
	// A step under a second would divide by zero in the query.
	for _, step := range []time.Duration{0, -time.Minute, time.Nanosecond, 999 * time.Millisecond} {
		if _, err := s.Read(context.Background(), "aa00aa00aa00aa00", from, from.Add(time.Minute), step); err == nil {
			t.Errorf("step %v was read", step)
		}
	}
}

func TestAMissingReadingStaysMissing(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s.Record("local", Sample{At: from, CPU: new(0.5)})
	points, err := s.Read(context.Background(), "local", from, from.Add(time.Minute), time.Minute)
	if err != nil || points[0].CPU == nil || points[0].Memory != nil || points[0].Disk != nil {
		t.Fatalf("%v %+v", err, points)
	}
}

func rows(t *testing.T, s *Store) (n int, oldest int64) {
	t.Helper()
	if err := s.db.QueryRow("SELECT count(*), coalesce(min(at), 0) FROM samples").Scan(&n, &oldest); err != nil {
		t.Fatal(err)
	}
	return n, oldest
}

// fill records a minute after the other until there is no room.
func fill(t *testing.T, s *Store, at time.Time) time.Time {
	t.Helper()
	for _, size := range []int{100, 1} {
		for {
			minutes := make([]Sample, size)
			for i := range minutes {
				minutes[i] = sample(at.Add(time.Duration(i)*time.Minute), 0.5)
			}
			if s.insert("local", minutes) != nil {
				break
			}
			at = at.Add(time.Duration(size) * time.Minute)
		}
	}
	return at
}

func TestAFullHistoryDeletesNothingAndRecordingGoesOn(t *testing.T) {
	t.Parallel()
	s, path := openTest(t, 3)
	at := fill(t, s, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	before, _ := rows(t, s)
	s.Record("local", sample(at, 0.5))
	if after, _ := rows(t, s); after != before {
		t.Fatalf("rows %d then %d", before, after)
	}
	st := s.Status()
	if st.Recording || !strings.Contains(st.Reason, "full") || !strings.Contains(st.Reason, "tries again") || strings.Contains(st.Reason, path) {
		t.Fatalf("status of a full history: %+v", st)
	}
	if _, err := s.db.Exec("PRAGMA max_page_count(1000)"); err != nil {
		t.Fatal(err)
	}
	s.Record("local", sample(at, 0.5))
	if after, _ := rows(t, s); after != before+1 || !s.Status().Recording {
		t.Fatalf("with room again: rows %d then %d, %+v", before, after, s.Status())
	}
}

func TestKeepDays(t *testing.T) {
	t.Parallel()
	s, path := openTest(t, 0)
	now := time.Now()
	s.Record("local", sample(now.AddDate(0, 0, -100), 0.5), sample(now.AddDate(0, 0, -40), 0.5), sample(now.AddDate(0, 0, -20), 0.5), sample(now, 0.5))
	for _, days := range []int{-1, MaxAgeDays + 1} {
		if err := s.Keep(t.Context(), days); err == nil {
			t.Fatalf("kept %d days", days)
		}
	}
	// Everything is kept when the owner says so, also after a restart.
	if err := s.Keep(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err := Open(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.trim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := rows(t, s); n != 4 || s.Status().KeepDays != 0 {
		t.Fatalf("%d samples are left when all are kept, %+v", n, s.Status())
	}
	// A file that nobody set the days in keeps the default.
	if _, err := s.db.Exec("PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	if s, err = Open(path, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.trim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n, _ := rows(t, s); n != 3 || s.Status().KeepDays != DefaultKeepDays {
		t.Fatalf("%d samples are left with no days set, %+v", n, s.Status())
	}
	if err := s.Keep(t.Context(), 30); err != nil {
		t.Fatal(err)
	}
	// The setting outlives a restart, and a backup has it.
	copied := filepath.Join(t.TempDir(), FileName)
	if err := Backup(t.Context(), path, copied); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for _, p := range []string{path, copied} {
		s, err := Open(p, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.trim(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n, _ := rows(t, s); n != 2 || s.Status().KeepDays != 30 {
			t.Fatalf("%d samples are left, %+v", n, s.Status())
		}
	}
}

func TestHistorySurvivesARestartAndBacksUp(t *testing.T) {
	t.Parallel()
	s, path := openTest(t, 0)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	s.Record("local", sample(at, 0.5))
	copyPath := filepath.Join(t.TempDir(), "copy.db")
	// The copy is taken while the history is open for writing.
	if err := Backup(context.Background(), path, copyPath); err != nil {
		t.Fatal(err)
	}
	s.Close()
	for _, p := range []string{path, copyPath} {
		again, err := Open(p, 0)
		if err != nil {
			t.Fatal(err)
		}
		points, err := again.Read(context.Background(), "local", at, at.Add(time.Minute), time.Minute)
		again.Close()
		if err != nil || points[0].CPU == nil {
			t.Fatalf("%s lost the sample: %v", p, err)
		}
	}
}

func TestOpenRefusesALinkAndADamagedFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, FileName)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(link, 0); err == nil {
		s.Close()
		t.Fatal("opened through a link")
	}
	damaged := filepath.Join(t.TempDir(), FileName)
	if err := os.WriteFile(damaged, []byte(strings.Repeat("not a database ", 400)), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(damaged, 0); err == nil {
		s.Close()
		t.Fatal("opened a damaged file")
	}
}

// A week of one host at one sample a minute, for the PR and the README.
func TestAWeekOfOneHost(t *testing.T) {
	t.Parallel()
	s, path := openTest(t, 0)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 7 * 24 * 60 {
		x := sample(at.Add(time.Duration(i)*time.Minute), float64(i%100)/100)
		if _, err := tx.Exec(`INSERT INTO samples VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, "0123456789abcdef", x.At.Unix(), *x.CPU, *x.Load,
			int64(16<<30), int64(9<<30), int64(500<<30), int64(320<<30)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	size := FileSize(path)
	t.Logf("a week of one host: %d bytes", size)
	if size <= 0 || size > 2<<20 {
		t.Fatalf("a week of one host is %d bytes", size)
	}
	points, err := s.Read(context.Background(), "0123456789abcdef", at, at.Add(7*24*time.Hour), 30*time.Minute)
	if err != nil || len(points) != 336 || points[335].CPU == nil {
		t.Fatalf("%v %d", err, len(points))
	}
}

// Samples come about a minute apart, not on the minute: a viewer on the
// agent, or plain jitter, leaves some minutes with none and others with two.
// No sample is missing there, so no minute reads as not recorded; a real
// three-minute stop still does, every minute of it.
func TestJitterIsNotAGapButAStopIs(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	host := "aa00aa00aa00aa00"
	from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	at := from.Add(58 * time.Second)
	// The jitter of a busy host and of when Brine receives each sample: 85 s,
	// 61 s, 47 s, 66 s, 73 s and 55 s apart, then steady.
	steps := []time.Duration{85, 61, 47, 66, 73, 55, 60, 59, 61}
	var times []time.Time
	for _, d := range steps {
		times = append(times, at)
		at = at.Add(d * time.Second)
	}
	stopped := at // the recorder stops: nothing for three minutes and more
	at = at.Add(4 * time.Minute)
	for range 5 {
		times = append(times, at)
		at = at.Add(60 * time.Second)
	}
	for _, t0 := range times {
		s.Record(host, sample(t0, 0.5))
	}
	to := at.Truncate(time.Minute)
	points, err := s.Read(context.Background(), host, from, to, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	var gaps []time.Time
	for _, p := range points[1:] { // the first minute is before the first sample
		if p.CPU == nil {
			gaps = append(gaps, p.Start)
		}
	}
	// The stop: the last sample before it is in the minute of stopped minus
	// 61 s, and the first after it four minutes on; the three whole minutes
	// between have none and say so.
	last, resumed := times[len(steps)-1], times[len(steps)]
	var want []time.Time
	for m := last.Truncate(time.Minute).Add(time.Minute); m.Before(resumed.Truncate(time.Minute)); m = m.Add(time.Minute) {
		want = append(want, m)
	}
	if len(want) < 3 || len(gaps) != len(want) {
		t.Fatalf("gaps %v, want %v (stopped %v)", gaps, want, stopped)
	}
	for i := range want {
		if !gaps[i].Equal(want[i]) {
			t.Fatalf("gaps %v, want %v", gaps, want)
		}
	}
}

// One sample missing between two that came a little early and late is still
// missing: 30 s, 92 s, (150 s not recorded), 207 s and 270 s leave 115 s
// between the samples around minute 2, which reads as not recorded.
func TestOneMissingSampleIsAGap(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	host := "aa00aa00aa00aa00"
	from := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, sec := range []int{30, 92, 207, 270} {
		s.Record(host, sample(from.Add(time.Duration(sec)*time.Second), 0.5))
	}
	points, err := s.Read(context.Background(), host, from, from.Add(5*time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range points {
		if recorded := p.CPU != nil; recorded == (i == 2) {
			t.Errorf("minute %d recorded=%v", i, recorded)
		}
	}
}
