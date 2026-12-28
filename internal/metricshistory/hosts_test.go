package metricshistory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// oddHosts are names the file can hold, in the order they are listed in: by
// their bytes. The store does not check them.
var oddHosts = []string{"", " ", "%", "A", "a", "a\x00b", "a b", "a'b", "aa", "aa00aa00aa00aa00", "local", "é"}

// Every host with a sample is listed once, in the order of the names' bytes.
func TestHostsListsEveryHostOnce(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	ctx := context.Background()
	if hosts, err := s.Hosts(ctx); err != nil || hosts != nil {
		t.Fatalf("an empty history: %q %v", hosts, err)
	}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, host := range slices.Backward(oddHosts) {
		s.Record(host, sample(at, 0.5), sample(at.Add(time.Minute), 0.5))
	}
	if hosts, err := s.Hosts(ctx); err != nil || !slices.Equal(hosts, oddHosts) {
		t.Fatalf("hosts %q %v", hosts, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if hosts, err := s.Hosts(cancelled); err == nil {
		t.Fatalf("a cancelled list reported success: %q", hosts)
	}
	s.Close()
	if hosts, err := s.Hosts(ctx); err == nil {
		t.Fatalf("a closed history listed %q", hosts)
	}
}

// The trim deletes what is older than the days to keep, of every host, and
// nothing else, also for a host of which nothing is left.
func TestTrimDeletesTheOldSamplesOfEveryHost(t *testing.T) {
	t.Parallel()
	s, _ := openTest(t, 0)
	ctx := context.Background()
	if err := s.Keep(ctx, 30); err != nil {
		t.Fatal(err)
	}
	if err := s.trim(ctx); err != nil {
		t.Fatalf("an empty history: %v", err)
	}
	now := time.Now()
	old, kept := now.AddDate(0, 0, -31), now.AddDate(0, 0, -29)
	for _, host := range oddHosts {
		s.Record(host, sample(old, 0.1), sample(kept, 0.2), sample(now, 0.3))
	}
	// More than one batch, all of it old.
	expired := make([]Sample, clearBatch+17)
	for i := range expired {
		expired[i] = sample(old.Add(-time.Duration(i)*time.Second), 0.1)
	}
	s.Record("gone", expired...)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.trim(cancelled); err == nil {
		t.Fatal("a cancelled trim reported success")
	}
	if n, _ := rows(t, s); n != 3*len(oddHosts)+len(expired) {
		t.Fatalf("a cancelled trim left %d samples", n)
	}
	if err := s.trim(ctx); err != nil {
		t.Fatal(err)
	}
	if n, oldest := rows(t, s); n != 2*len(oddHosts) || oldest != kept.Unix() {
		t.Fatalf("%d samples are left, the oldest at %d, want %d from %d", n, oldest, 2*len(oddHosts), kept.Unix())
	}
	for _, host := range oddHosts {
		if p, err := s.Preview(ctx, host, now.Add(time.Hour)); err != nil || host != "" && p.Samples != 2 {
			t.Fatalf("host %q: %+v %v", host, p, err)
		}
	}
	if hosts, err := s.Hosts(ctx); err != nil || !slices.Equal(hosts, oddHosts) {
		t.Fatalf("hosts %q %v", hosts, err)
	}
	s.Close()
	if err := s.trim(ctx); err == nil {
		t.Fatal("a closed history was trimmed")
	}
}

// Neither the list of hosts nor the trim reads every sample. Not parallel: it
// replaces deleteBatch.
func TestListingAndTrimmingSeekOnThePrimaryKey(t *testing.T) {
	s, _ := openTest(t, 0)
	s.Record("local", sample(time.Now().AddDate(0, 0, -2), 0.5))
	if err := s.Keep(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	original := deleteBatch
	t.Cleanup(func() { deleteBatch = original })
	var deletes []string
	deleteBatch = func(cond string) string {
		deletes = append(deletes, original(cond))
		return original(cond)
	}
	if err := s.trim(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(deletes) != 1 {
		t.Fatalf("the trim of one host ran %q", deletes)
	}
	check := func(name, want, query string, args ...any) {
		plan := explain(t, s, query, args...)
		if !slices.Contains(plan, want) || slices.ContainsFunc(plan, func(line string) bool { return strings.HasPrefix(line, "SCAN samples") }) {
			t.Errorf("%s: %q", name, plan)
		}
	}
	check("hosts", "SEARCH samples USING PRIMARY KEY (host>?)", hostsQuery)
	check("trim", "SEARCH samples USING PRIMARY KEY (host=? AND at<?)", deletes[0], "local", 0, clearBatch)
}

func explain(t *testing.T, s *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plan
}
