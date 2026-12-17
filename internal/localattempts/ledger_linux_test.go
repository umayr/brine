//go:build linux

package localattempts

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testDir(t *testing.T) string {
	t.Helper()
	home := os.Getenv("HOME")
	if home == "" {
		t.Fatal("HOME not set")
	}
	p, e := os.MkdirTemp(home, ".localattempts-test-")
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { os.RemoveAll(p) })
	return p
}
func input(now time.Time) Input {
	return Input{Stack: "stack", Actor: "operator", Source: "workspace", Action: "deploy", TargetDigest: strings.Repeat("a", 64), RegisteredAt: now, SourceUpdatedAt: now}
}
func TestLifecycle(t *testing.T) {
	p := testDir(t)
	if _, e := Open(p); e == nil {
		t.Fatal("open uninitialized")
	}
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	if e := Initialize(p); e == nil {
		t.Fatal("reset")
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	id, e := s.Begin(input(now), now)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = Open(p); e == nil {
		t.Fatal("lock not held")
	}
	if e = s.Close(); e != nil {
		t.Fatal(e)
	}
	s, e = Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	rs, e := s.List("stack", now)
	if e != nil || len(rs) != 1 || rs[0].State != Pending || rs[0].ID != id {
		t.Fatalf("pending: %v %v", rs, e)
	}
	rs, e = s.List("stack", now.Add(time.Nanosecond))
	if e != nil || len(rs) != 0 {
		t.Fatal("registration mismatch")
	}
	if e = s.Finish(id, ReturnedOK, now.Add(time.Second)); e != nil {
		t.Fatal(e)
	}
	if e = s.Finish(id, Unknown, now.Add(time.Second)); e == nil {
		t.Fatal("replay")
	}
	if e = s.Finish(strings.Repeat("a", 32), Unknown, now); e == nil {
		t.Fatal("missing id")
	}
}
func TestCorruptionAndCapacity(t *testing.T) {
	p := testDir(t)
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	for j := 0; j < maxRecords; j++ {
		if _, e = s.Begin(input(now), now); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = s.Begin(input(now), now); !errors.Is(e, ErrCapacity) {
		t.Fatal("capacity not reported")
	}
	s.Close()
	file := filepath.Join(p, dataFile)
	b, e := os.ReadFile(file)
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(file, append(b, '\n'), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = Open(p); e == nil {
		t.Fatal("noncanonical accepted")
	}
	after, e := os.ReadFile(file)
	if e != nil || string(after) != string(append(b, '\n')) {
		t.Fatal("corruption repaired")
	}
}
func TestRootReplacementRefusesFurtherWrites(t *testing.T) {
	p := testDir(t)
	if err := Initialize(p); err != nil {
		t.Fatal(err)
	}
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	before, err := os.ReadFile(filepath.Join(p, dataFile))
	if err != nil {
		t.Fatal(err)
	}
	held := p + "-held"
	if err := os.Rename(p, held); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(held) })
	if err := os.Mkdir(p, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := s.Begin(input(now), now); !errors.Is(err, ErrUnavailable) {
		t.Fatal("replacement root enabled a write")
	}
	after, err := os.ReadFile(filepath.Join(held, dataFile))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("original ledger changed")
	}
	if _, err := Open(p); !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing replacement ledger became available")
	}
}

func TestOpenDoesNotFollowLedgerSymlink(t *testing.T) {
	p, outside := testDir(t), testDir(t)
	if err := Initialize(outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, dataFile), filepath.Join(p, dataFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(p); !errors.Is(err, ErrUnavailable) {
		t.Fatal("symlink was followed")
	}
}

func TestProtocolMismatch(t *testing.T) {
	for _, data := range []string{`{"version":2,"records":[]}`, `{"version":1,"version":1,"records":[]}`, `{"version":1}`, `{"version":1,"records":[],"extra":1}`} {
		t.Run(data, func(t *testing.T) {
			p := testDir(t)
			if e := os.WriteFile(filepath.Join(p, dataFile), []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e := Open(p); e == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestSourceRevisionPersistsAndIsValidated(t *testing.T) {
	p := testDir(t)
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	now := time.Now().UTC()
	in := input(now)
	in.SourceRevision = strings.Repeat("b", 64)
	id, e := s.Begin(in, now)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Finish(id, ReturnedOK, now); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(p) // the canonical re-encode check must accept the new field
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	rs, e := s.List("stack", now)
	if e != nil || len(rs) != 1 || rs[0].Input.SourceRevision != in.SourceRevision {
		t.Fatalf("revision lost: %v %v", rs, e)
	}
	for name, bad := range map[string]Input{
		"short":      {SourceRevision: "abc"},
		"upper":      {SourceRevision: strings.Repeat("B", 64)},
		"non-deploy": {SourceRevision: strings.Repeat("b", 64), Action: "restart"},
	} {
		x := input(now)
		x.SourceRevision = bad.SourceRevision
		if bad.Action != "" {
			x.Action = bad.Action
		}
		if _, e := s.Begin(x, now); e == nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// An older ledger without the field stays readable.
	in2 := input(now)
	if _, e := s.Begin(in2, now); e != nil {
		t.Fatal(e)
	}
}

func TestListAllReturnsEveryRecordNewestFirst(t *testing.T) {
	p := testDir(t)
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	now := time.Now().UTC().Truncate(time.Second)
	a, e := s.Begin(input(now), now)
	if e != nil {
		t.Fatal(e)
	}
	other := input(now.Add(-time.Hour))
	other.Stack = "other"
	b, e := s.Begin(other, now.Add(time.Second))
	if e != nil {
		t.Fatal(e)
	}
	all, e := s.ListAll()
	if e != nil || len(all) != 2 || all[0].ID != b || all[1].ID != a {
		t.Fatalf("ListAll = %+v, %v", all, e)
	}
}

func TestOperationEvidenceIsAdditiveAndValidated(t *testing.T) {
	p := testDir(t)
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	plain, _ := s.Begin(input(now), now)
	withOp, _ := s.Begin(input(now), now)
	bad, _ := s.Begin(input(now), now)
	for name, op := range map[string]*Operation{
		"bad id":                {ID: "op_1", Outcome: "succeeded", Effects: "complete"},
		"bad outcome":           {Outcome: "ok", Effects: "complete"},
		"bad effects":           {Outcome: "failed", Effects: "mostly"},
		"unknown needs unknown": {Outcome: "unknown", Effects: "none"},
		"id with uppercase":     {ID: "op_0123456789ABCDEF0123456789abcdef", Outcome: "failed", Effects: "none"},
	} {
		if e = s.FinishOperation(bad, ReturnedError, now.Add(time.Second), op); e == nil {
			t.Fatal(name, "accepted")
		}
	}
	id := "op_0123456789abcdef0123456789abcdef"
	if e = s.FinishOperation(withOp, ReturnedError, now.Add(time.Second), &Operation{ID: id, Outcome: "failed", Effects: "partial"}); e != nil {
		t.Fatal(e)
	}
	if e = s.Finish(plain, ReturnedOK, now.Add(time.Second)); e != nil {
		t.Fatal(e)
	}
	// Dill returned nothing usable: no ID, unknown outcome and effects.
	if e = s.FinishOperation(bad, Unknown, now.Add(time.Second), &Operation{Outcome: "unknown", Effects: "unknown"}); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s, e = Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	rs, e := s.List("stack", now)
	if e != nil || len(rs) != 3 {
		t.Fatal(rs, e)
	}
	byID := map[string]Record{}
	for _, r := range rs {
		byID[r.ID] = r
	}
	if byID[plain].Operation != nil || byID[withOp].Operation == nil || byID[withOp].Operation.ID != id || byID[withOp].Operation.Effects != "partial" || byID[bad].Operation == nil || byID[bad].Operation.ID != "" {
		t.Fatalf("operation evidence: %+v", byID)
	}
	raw, e := os.ReadFile(filepath.Join(p, dataFile))
	if e != nil || strings.Count(string(raw), `"operation"`) != 2 {
		t.Fatalf("only attempts with a result carry the optional field: %v", e)
	}
}

func TestOperationMustMatchTheRecordedState(t *testing.T) {
	p := testDir(t)
	if e := Initialize(p); e != nil {
		t.Fatal(e)
	}
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	now := time.Now().UTC()
	for name, c := range map[string]struct {
		state State
		op    Operation
		ok    bool
	}{
		"ok with a failure":            {ReturnedOK, Operation{Outcome: "failed", Effects: "none"}, false},
		"ok with partial effects":      {ReturnedOK, Operation{Outcome: "succeeded", Effects: "partial"}, false},
		"ok with a clean success":      {ReturnedOK, Operation{Outcome: "succeeded", Effects: "complete"}, true},
		"error with a success":         {ReturnedError, Operation{Outcome: "succeeded", Effects: "complete"}, false},
		"error with unknown":           {ReturnedError, Operation{Outcome: "failed", Effects: "unknown"}, false},
		"error with partial":           {ReturnedError, Operation{Outcome: "failed", Effects: "partial"}, true},
		"unknown with a contradiction": {Unknown, Operation{Outcome: "succeeded", Effects: "complete"}, true},
	} {
		id, e := s.Begin(input(now), now)
		if e != nil {
			t.Fatal(e)
		}
		op := c.op
		if e = s.FinishOperation(id, c.state, now.Add(time.Second), &op); (e == nil) != c.ok {
			t.Errorf("%s: %v", name, e)
		}
		if e != nil {
			// Leave the record pending for a later state; it is not reused.
			continue
		}
	}
}
