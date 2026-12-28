package audit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func entry(i int) Entry {
	return Entry{Time: time.Date(2026, 1, 2, 3, 4, i%60, 0, time.UTC), Actor: "admin", Via: "cookie", Action: "stack.deploy", Object: fmt.Sprintf("stack-%d", i), Result: ResultAccepted, Status: 200}
}

func TestAppendAndReadNewestFirst(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	for i := range 5 {
		s.Record(entry(i))
	}
	page, err := s.Read("", 0, 3)
	if err != nil || page.Total != 5 || len(page.Entries) != 3 || page.Entries[0].Object != "stack-4" {
		t.Fatalf("%+v %v", page, err)
	}
	page, _ = s.Read("STACK-1", 0, 10)
	if page.Total != 1 || page.Entries[0].Object != "stack-1" {
		t.Fatalf("filter: %+v", page)
	}
	page, _ = s.Read("", 4, 10)
	if len(page.Entries) != 1 || page.Entries[0].Object != "stack-0" {
		t.Fatalf("offset: %+v", page)
	}
	info, _ := os.Stat(s.Path())
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", info.Mode())
	}
}

func TestEmptyIsOKAndMissingDirectoryIsNotUnavailable(t *testing.T) {
	t.Parallel()
	s := Open(filepath.Join(t.TempDir(), "audit"), 0)
	if st := s.Status(); st.State != StateOK || st.Entries != 0 {
		t.Fatalf("%+v", st)
	}
	if page, err := s.Read("", 0, 10); err != nil || page.Total != 0 {
		t.Fatalf("%+v %v", page, err)
	}
	var b bytes.Buffer
	if err := s.Export(&b); err != nil || b.Len() != 0 {
		t.Fatalf("%v", err)
	}
}

// A full log drops its oldest entries and goes on recording. Reading, export
// and backup cover both files.
func TestFullLogDropsTheOldestAndGoesOn(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), MinMaxBytes)
	n := 0
	for ; n < 3000; n++ {
		s.Record(entry(n))
	}
	st := s.Status()
	if st.State != StateOK || st.Dropped != 0 || st.Used > st.Max || st.Entries >= n || st.Entries == 0 {
		t.Fatalf("%+v", st)
	}
	for _, path := range []string{s.Path(), s.OlderPath()} {
		if info, err := os.Stat(path); err != nil || info.Size() == 0 || info.Size() > MinMaxBytes/2 {
			t.Fatal(path, info, err)
		}
	}
	oldest := fmt.Sprintf("stack-%d", n-st.Entries)
	page, err := s.Read("", 0, st.Entries)
	if err != nil || len(page.Entries) != st.Entries || page.Entries[0].Object != fmt.Sprintf("stack-%d", n-1) || page.Entries[st.Entries-1].Object != oldest {
		t.Fatal(len(page.Entries), err)
	}
	if last, err := s.Read("", st.Entries-1, 1); err != nil || last.Entries[0].Object != oldest || last.Total != st.Entries {
		t.Fatal(last, err)
	}
	if found, err := s.Read(oldest, 0, 5); err != nil || found.Total == 0 {
		t.Fatal("the older file was not searched", err)
	}
	var out bytes.Buffer
	if err := s.Export(&out); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(t.TempDir(), FileName)
	if err := s.BackupTo(t.Context(), backup); err != nil {
		t.Fatal(err)
	}
	copied, err := os.ReadFile(backup)
	if err != nil || !bytes.Equal(copied, out.Bytes()) || bytes.Count(copied, []byte("\n")) != st.Entries {
		t.Fatal(len(copied), out.Len(), err)
	}
	// A restored copy holds it all in one file, and goes on.
	restored := Open(filepath.Dir(backup), MinMaxBytes)
	restored.Record(entry(n))
	if st := restored.Status(); st.State != StateOK || st.Dropped != 0 {
		t.Fatalf("%+v", st)
	}
}

// Unauthenticated traffic alone never sets the file aside, so it cannot push
// out what others did.
func TestAnonymousEntriesCannotPushOutTheLog(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), MinMaxBytes)
	clock := time.Now()
	s.now = func() time.Time { return clock }
	s.Record(entry(0))
	anonymous := func() {
		clock = clock.Add(anonymousEvery)
		e := entry(1)
		e.Actor, e.Untrusted = Anonymous, true
		s.Record(e)
	}
	for range 2000 {
		anonymous()
	}
	st := s.Status()
	if st.State != StateOK || st.Used > st.Max/2 || st.Throttled == 0 || st.WriteFailed {
		t.Fatalf("%+v", st)
	}
	if _, err := os.Stat(s.OlderPath()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("anonymous entries set the log aside", err)
	}
	// The share holds after a restart.
	again := Open(filepath.Dir(s.Path()), MinMaxBytes)
	e := entry(2)
	e.Actor, e.Untrusted = Anonymous, true
	again.Record(e)
	if again.Status().Entries != st.Entries {
		t.Fatal("the share was forgotten")
	}
	// A burst is limited without any time passing.
	s2 := Open(t.TempDir(), 0)
	s2.now = func() time.Time { return clock }
	for i := range 100 {
		e := entry(i)
		e.Actor, e.Untrusted = Anonymous, true
		s2.Record(e)
	}
	if st := s2.Status(); st.Entries != anonymousBurst || st.Throttled != 100-anonymousBurst {
		t.Fatalf("%+v", st)
	}
}

func unavailable(t *testing.T, s *Store) {
	t.Helper()
	if st := s.Status(); st.State != StateUnavailable || st.Reason == "" {
		t.Fatalf("want unavailable, got %+v", st)
	}
	if page, err := s.Read("", 0, 10); err != ErrUnavailable || len(page.Entries) != 0 {
		t.Fatalf("read of an unavailable log: %+v %v", page, err)
	}
	if err := s.Export(&bytes.Buffer{}); err != ErrUnavailable {
		t.Fatalf("export of an unavailable log: %v", err)
	}
}

func TestCorruptLogIsUnavailableNotEmpty(t *testing.T) {
	t.Parallel()
	for name, content := range map[string]string{
		"garbage":         "not json\n",
		"bad then normal": "garbage\n" + `{"time":"2026-01-02T03:04:05Z","actor":"a","action":"x","result":"accepted","status":200}` + "\n",
		"unknown field":   `{"time":"2026-01-02T03:04:05Z","actor":"a","action":"x","result":"accepted","status":200,"body":"x"}` + "\n",
		"no action":       `{"time":"2026-01-02T03:04:05Z","actor":"a"}` + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			s := Open(t.TempDir(), 0)
			if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			unavailable(t, s)
			// Recording must not extend a damaged file, and must not block.
			s.Record(entry(1))
			b, _ := os.ReadFile(s.Path())
			if string(b) != content {
				t.Fatal("a damaged log was modified")
			}
		})
	}
}

func TestUnreadableOrNonPrivateLogIsUnavailable(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	s.Record(entry(1))
	if err := os.Chmod(s.Path(), 0o644); err != nil {
		t.Fatal(err)
	}
	unavailable(t, s)
	if err := os.Chmod(s.Path(), 0o000); err != nil {
		t.Fatal(err)
	}
	unavailable(t, s)
	_ = os.Chmod(s.Path(), 0o600)
	if st := s.Status(); st.State != StateOK {
		t.Fatalf("recovered log: %+v", st)
	}
}

func TestLogThatIsADirectoryIsUnavailable(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	if err := os.Mkdir(s.Path(), 0o700); err != nil {
		t.Fatal(err)
	}
	unavailable(t, s)
}

func TestUnwritableDirectoryIsReported(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := Open(filepath.Join(dir, "audit"), 0)
	if err := os.Chmod(s.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.dir, 0o700)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	s.Record(entry(1))
	// A failed write is its own warning; the log itself is not unreadable.
	if st := s.Status(); st.State != StateOK || !st.WriteFailed || st.Dropped != 1 {
		t.Fatalf("%+v", st)
	}
	os.Chmod(s.dir, 0o700)
	s.Record(entry(2))
	if st := s.Status(); st.WriteFailed || st.Entries != 1 {
		t.Fatalf("recording did not recover: %+v", st)
	}
}

func TestFieldsAreBoundedAndCleaned(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	e := entry(1)
	e.Object = strings.Repeat("x", 5000) + "\n"
	e.Actor = "ad\nmin"
	s.Record(e)
	page, err := s.Read("", 0, 1)
	if err != nil || len(page.Entries) != 1 || len(page.Entries[0].Object) > 160 || page.Entries[0].Actor != "admin" {
		t.Fatalf("%+v %v", page, err)
	}
}

func TestValidateMax(t *testing.T) {
	t.Parallel()
	for max, ok := range map[int64]bool{0: true, MinMaxBytes: true, MinMaxBytes - 1: false, MaxMaxBytes: true, MaxMaxBytes + 1: false, -1: false} {
		if ValidateMax(max) != ok {
			t.Errorf("ValidateMax(%d) != %v", max, ok)
		}
	}
}

// ----------------------------------------------------------------- middleware

func TestMiddlewareSkipsReads(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	r := chi.NewRouter()
	r.Use(Middleware(s, r))
	r.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) {})
	for _, req := range []*http.Request{httptest.NewRequest("GET", "/api/stacks", nil), httptest.NewRequest("HEAD", "/x", nil)} {
		r.ServeHTTP(httptest.NewRecorder(), req)
	}
	if st := s.Status(); st.Entries != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestMiddlewareResultsAndUnmapped(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	r := chi.NewRouter()
	r.Use(Middleware(s, r))
	for path, status := range map[string]int{"/api/stacks/{host}/{name}/up": 200, "/api/stacks/{host}/{name}/stop": 403, "/api/stacks/{host}/{name}/down": 409, "/api/stacks/{host}/{name}/start": 500} {
		r.Post(path, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
	}
	r.Post("/brand-new-route", func(http.ResponseWriter, *http.Request) {})
	for _, p := range []string{"/api/stacks/local/a/up", "/api/stacks/local/a/stop", "/api/stacks/local/a/down", "/api/stacks/local/a/start", "/brand-new-route", "/nowhere"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", p, nil))
	}
	page, _ := s.Read("", 0, 10)
	want := []struct{ action, result string }{
		{Unmatched, ResultInvalid}, {Unmapped, ResultAccepted}, {"stack.start", ResultError}, {"stack.down", ResultInvalid}, {"stack.stop", ResultRefused}, {"stack.deploy", ResultAccepted},
	}
	if len(page.Entries) != len(want) {
		t.Fatalf("%+v", page.Entries)
	}
	for i, w := range want {
		if e := page.Entries[i]; e.Action != w.action || e.Result != w.result {
			t.Errorf("%d: %+v want %+v", i, e, w)
		}
	}
}

func TestMiddlewareRecordsAPanicAsAnError(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() { _ = recover() }()
			next.ServeHTTP(w, r)
		})
	})
	r.Use(Middleware(s, r))
	r.Post("/api/stacks/{host}/{name}/up", func(http.ResponseWriter, *http.Request) { panic("boom") })
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/stacks/local/a/up", nil))
	if page, _ := s.Read("", 0, 1); len(page.Entries) != 1 || page.Entries[0].Result != ResultError {
		t.Fatalf("%+v", page)
	}
}

func TestRequestIDMustBeAShortToken(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{"req-1": "req-1", "a b": "", "x\ny": "", strings.Repeat("a", 65): ""} {
		r := httptest.NewRequest("POST", "/", nil)
		r.Header.Set("X-Request-Id", id)
		if got := requestID(r); got != want {
			t.Errorf("%q: %q", id, got)
		}
	}
}

func TestTornTailIsTerminatedAndRecordingContinues(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	s.Record(entry(1))
	f, err := os.OpenFile(s.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"time":"2026-01-02T03:04:05Z","actor":"ad`) // a crash or full disk mid-append
	f.Close()
	if st := s.Status(); st.State != StateOK || !st.Recovered {
		t.Fatalf("a torn tail must not make the log unavailable: %+v", st)
	}
	before, _ := os.ReadFile(s.Path())
	s.Record(entry(2))
	after, _ := os.ReadFile(s.Path())
	if !bytes.HasPrefix(after, before) {
		t.Fatal("existing bytes were changed or deleted")
	}
	page, err := s.Read("", 0, 10)
	if err != nil || page.Status.State != StateOK {
		t.Fatalf("%+v %v", page, err)
	}
	var actions []string
	for _, e := range page.Entries {
		actions = append(actions, e.Action+"/"+e.Object)
	}
	if strings.Join(actions, ",") != "stack.deploy/stack-2,"+ActionRecovered+"/,stack.deploy/stack-1" {
		t.Fatalf("%v", actions)
	}
	// A fresh process validates the same file and keeps recording.
	again := Open(filepath.Dir(s.Path()), 0)
	again.Record(entry(3))
	if st := again.Status(); st.State != StateOK || st.Entries != 4 || !st.Recovered {
		t.Fatalf("%+v", st)
	}
}

func TestTornTailAfterAFailedWriteRecoversOnTheNextRecord(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	s.Record(entry(1))
	// Simulate a failed write that left half an entry and cleared the cache.
	f, _ := os.OpenFile(s.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"time":"2026`)
	f.Close()
	s.mu.Lock()
	s.last = cache{}
	s.mu.Unlock()
	s.Record(entry(2))
	if st := s.Status(); st.State != StateOK || st.Entries != 3 || st.Dropped != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestBackupCopiesAnAppendBoundaryAndRefusesSymlinks(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	s.Record(entry(1))
	dst := filepath.Join(t.TempDir(), "x", "copy.jsonl")
	if err := s.BackupTo(t.Context(), dst); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(s.Path())
	b, _ := os.ReadFile(dst)
	if !bytes.Equal(a, b) {
		t.Fatal("copy differs")
	}
	// A damaged log is still copied (evidence), but a symlink is never followed.
	os.WriteFile(s.Path(), []byte("garbage\n"), 0o600)
	if err := s.BackupTo(t.Context(), filepath.Join(t.TempDir(), "d.jsonl")); err != nil {
		t.Fatalf("damaged log not backed up: %v", err)
	}
	target := filepath.Join(t.TempDir(), "real")
	os.WriteFile(target, []byte("x\n"), 0o600)
	os.Remove(s.Path())
	if err := os.Symlink(target, s.Path()); err != nil {
		t.Skip(err)
	}
	if err := s.BackupTo(t.Context(), filepath.Join(t.TempDir(), "e.jsonl")); err == nil {
		t.Fatal("a symlinked log was backed up")
	}
	s.Record(entry(2))
	if b, _ := os.ReadFile(target); string(b) != "x\n" {
		t.Fatal("recording followed a symlink")
	}
}

func TestReadsDoNotBlockAppends(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	for i := range 50 {
		s.Record(entry(i))
	}
	rc, err := s.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	done := make(chan struct{})
	go func() { s.Record(entry(99)); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("an open export blocked recording")
	}
	b, _ := io.ReadAll(rc)
	if n := bytes.Count(b, []byte("\n")); n != 50 {
		t.Fatalf("snapshot has %d entries, want the 50 present when it was taken", n)
	}
}

func TestPagingReadsBackwardsAcrossChunksAndExcludesTheTornTail(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), MaxMaxBytes)
	const n = 1500 // well over one 128 KiB read chunk
	for i := range n {
		s.Record(entry(i))
	}
	f, _ := os.OpenFile(s.Path(), os.O_APPEND|os.O_WRONLY, 0o600)
	f.WriteString(`{"time":"2026-01-02T03:04:05Z","actor":"tor`)
	f.Close()
	if st := s.Status(); st.Entries != n || st.State != StateOK {
		t.Fatalf("the torn tail was counted: %+v", st)
	}
	for _, c := range []struct{ offset, limit int }{{0, 3}, {0, 100}, {700, 50}, {n - 2, 10}} {
		page, err := s.Read("", c.offset, c.limit)
		if err != nil || page.Total != n {
			t.Fatalf("%+v: total %d err %v", c, page.Total, err)
		}
		for i, e := range page.Entries {
			if want := fmt.Sprintf("stack-%d", n-1-c.offset-i); e.Object != want {
				t.Fatalf("%+v row %d: %s, want %s", c, i, e.Object, want)
			}
		}
		if want := min(c.limit, n-c.offset); len(page.Entries) != want {
			t.Fatalf("%+v: %d rows, want %d", c, len(page.Entries), want)
		}
	}
	page, _ := s.Read("stack-7", 0, 1000)
	if page.Total != 111 || len(page.Entries) != 111 { // 7, 70-79 and 700-799
		t.Fatalf("filter total %d rows %d", page.Total, len(page.Entries))
	}
	if page, _ := s.Read("tor", 0, 10); len(page.Entries) != 0 {
		t.Fatal("the torn tail was shown")
	}
}

func probeRouter(t *testing.T, s *Store, status int) *chi.Mux {
	r := chi.NewRouter()
	r.Use(middleware.CleanPath)
	r.Use(Middleware(s, r))
	h := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
	r.Post("/api/backup", h)
	r.Get("/settings/audit/export", h)
	r.Handle("/static/*", http.HandlerFunc(h))
	r.Post("/hooks/trg_{id}", h)
	return r
}

func TestNonCanonicalPathsAreAuditedAsTheirCanonicalRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ method, path, action string }{
		{"POST", "//api/backup", "backup.run"},
		{"POST", "/api/./backup", "backup.run"},
		{"POST", "/api/backup/", "backup.run"},
		{"POST", "/api/x/../backup", "backup.run"},
		{"POST", "/static/../api/backup", "backup.run"},
		{"GET", "/static/../settings/audit/export", "audit.export"},
		{"GET", "/settings//audit/export", "audit.export"},
		{"GET", "/settings/./audit/export/", "audit.export"},
		{"POST", "/static/app.js", "static.request"},
	} {
		s := Open(t.TempDir(), 0)
		r := probeRouter(t, s, 200)
		req := httptest.NewRequest(tc.method, "http://example.test/", nil)
		req.URL.Path = tc.path
		r.ServeHTTP(httptest.NewRecorder(), req)
		page, _ := s.Read("", 0, 10)
		var got []string
		for _, e := range page.Entries {
			got = append(got, e.Action+"/"+e.Result)
		}
		want := tc.action + "/" + ResultAccepted
		if StartsOperation(tc.action) {
			want = tc.action + "/" + ResultAccepted // the started entry needs authentication, which this router lacks
		}
		if len(got) != 1 || got[0] != want {
			t.Errorf("%s %q: %v, want [%s]", tc.method, tc.path, got, want)
		}
	}
}

func TestIngressIsOnlyASignedDeliveryThatWasAccepted(t *testing.T) {
	t.Parallel()
	id := "trg_" + strings.Repeat("a", 32)
	s := Open(t.TempDir(), 0)
	r := probeRouter(t, s, 202)
	for range 3 * anonymousBurst { // verified deliveries are never throttled
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/hooks/"+id, nil))
	}
	st := s.Status()
	if st.Entries != 3*anonymousBurst || st.Throttled != 0 {
		t.Fatalf("%+v", st)
	}
	page, _ := s.Read("", 0, 1)
	if e := page.Entries[0]; e.Actor != "webhook" || e.Via != "signature" || e.Result != ResultAccepted || e.Object != id {
		t.Fatalf("%+v", e)
	}
	// A failed delivery is anonymous, refused and throttled.
	s2 := Open(t.TempDir(), 0)
	r2 := probeRouter(t, s2, 401)
	for range 3 * anonymousBurst {
		r2.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/hooks/"+id, nil))
	}
	st = s2.Status()
	page, _ = s2.Read("", 0, 1)
	if st.Entries != anonymousBurst || st.Throttled != 2*anonymousBurst || page.Entries[0].Actor != Anonymous || page.Entries[0].Result != ResultRefused || page.Entries[0].Via != "" {
		t.Fatalf("%+v %+v", st, page.Entries)
	}
	// A path that is not the exact trigger shape is not ingress, and gets no webhook identity.
	for _, p := range []string{"/hooks/trg_short", "/hooks/trg_" + strings.Repeat("A", 32), "/hooks/trg_" + strings.Repeat("a", 33), "/hooks//trg_" + strings.Repeat("a", 32)} {
		s3 := Open(t.TempDir(), 0)
		r3 := probeRouter(t, s3, 202)
		req := httptest.NewRequest("POST", "http://example.test/", nil)
		req.URL.Path = p
		r3.ServeHTTP(httptest.NewRecorder(), req)
		page, _ := s3.Read("", 0, 1)
		if len(page.Entries) != 1 || page.Entries[0].Action == ingressAction || page.Entries[0].Actor == "webhook" || page.Entries[0].Object != "" {
			t.Errorf("%s: %+v", p, page.Entries)
		}
	}
}

// An entry names the volumes it was sent to delete, and one with more names than
// fit counts the rest instead of being lost.
func TestVolumeNamesAreKeptAndTheOverflowCounted(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), MinMaxBytes)
	few, many := entry(0), entry(1)
	few.Volumes = []string{"web_data", "web_logs"}
	for i := range 200 {
		many.Volumes = append(many.Volumes, fmt.Sprintf("web_%0100d", i))
	}
	s.Record(few)
	s.Record(many)
	page, err := s.Read("", 0, 10)
	if err != nil || page.Total != 2 || page.Status.Dropped != 0 {
		t.Fatalf("%+v %v", page, err)
	}
	kept := page.Entries[0].Volumes
	rest := 200 - (len(kept) - 1)
	if len(kept) < 20 || kept[0] != many.Volumes[0] || kept[len(kept)-1] != fmt.Sprintf("and %d more", rest) {
		t.Fatalf("kept %d: %v", len(kept), kept)
	}
	if got := page.Entries[1].Volumes; len(got) != 2 || got[1] != "web_logs" {
		t.Fatalf("few: %v", got)
	}
}

func TestADeployIsFoundByItsOldAndItsNewName(t *testing.T) {
	t.Parallel()
	s := Open(t.TempDir(), 0)
	old := entry(1)
	old.Action = "stack.host_deploy"
	s.Record(old)
	s.Record(entry(2))
	plan := entry(3)
	plan.Action = "stack.host_plan"
	s.Record(plan)
	for filter, want := range map[string]int{"stack.deploy": 2, "stack.host_deploy": 2, "host_deploy": 1, "Stack.Host": 2, "": 3} {
		if page, err := s.Read(filter, 0, 10); err != nil || page.Total != want || len(page.Entries) != want {
			t.Errorf("%q: %d entries, want %d: %v", filter, page.Total, want, err)
		}
	}
}
