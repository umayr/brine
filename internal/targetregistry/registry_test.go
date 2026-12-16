package targetregistry

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func record() Record { return syntheticHistoryTarget("server") }
func registry(t *testing.T) *Registry {
	t.Helper()
	r, e := Open(filepath.Join(t.TempDir(), "registry"))
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestAddAndIdentity(t *testing.T) {
	r := registry(t)
	v := record()
	if !errors.Is(r.Add(v, Record{}), ErrUnconfirmed) {
		t.Fatal("unconfirmed add")
	}
	if e := r.Add(v, v); e != nil {
		t.Fatal(e)
	}
	if !errors.Is(r.Add(v, v), ErrConflict) {
		t.Fatal("duplicate accepted")
	}
	got, e := r.Get(v.ID)
	if e != nil || got != v {
		t.Fatal(got, e)
	}
}
func TestCorruptionFailsClosed(t *testing.T) {
	for _, data := range []string{`{}`, `{"version":1,"targets":null}`, `{"version":1,"version":1,"targets":[]}`, `{"version":1,"targets":[],"password":"secret"}`, `{"version":1,"targets":[]} {}`, `{broken`, `{"version":2,"targets":[]}`} {
		t.Run(data, func(t *testing.T) {
			r := registry(t)
			if e := os.WriteFile(filepath.Join(r.dir, "targets.json"), []byte(data), 0600); e != nil {
				t.Fatal(e)
			}
			if _, e := r.List(); e == nil {
				t.Fatal("accepted corrupt data")
			}
			if e := r.Add(record(), record()); e == nil {
				t.Fatal("overwrote corrupt data")
			}
		})
	}
	r := registry(t)
	if e := r.Add(record(), record()); e != nil {
		t.Fatal(e)
	}
	b, e := os.ReadFile(filepath.Join(r.dir, "targets.json"))
	if e != nil {
		t.Fatal(e)
	}
	s := string(b)
	start := strings.Index(s, "    {")
	end := strings.LastIndex(s, "    }")
	if start < 0 || end < 0 {
		t.Fatal(s)
	}
	duplicate := s[:end+5] + "," + s[start:end+5] + s[end+5:]
	if e = os.WriteFile(filepath.Join(r.dir, "targets.json"), []byte(duplicate), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = r.List(); e == nil {
		t.Fatal("accepted duplicate records")
	}
}
func TestValidationAndStorage(t *testing.T) {
	r := registry(t)
	v := record()
	for _, mutate := range []func(*Record){func(x *Record) { x.HTTPSAddress = "host.example:9443" }, func(x *Record) { x.HTTPSPairing = "{}" }, func(x *Record) { x.Revision = 2 }, func(x *Record) { x.ID = "bad id" }, func(x *Record) { x.ID = "" }} {
		x := v
		mutate(&x)
		if r.Add(x, x) == nil {
			t.Fatalf("accepted %+v", x)
		}
	}
	if e := r.Add(v, v); e != nil {
		t.Fatal(e)
	}
	st, e := os.Stat(filepath.Join(r.dir, "targets.json"))
	if e != nil || st.Mode().Perm() != 0600 {
		t.Fatal(st, e)
	}
}
func TestConcurrentAdd(t *testing.T) {
	r := registry(t)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- r.Add(record(), record()) }()
	}
	wg.Wait()
	close(errs)
	ok, conflict := 0, 0
	for e := range errs {
		if e == nil {
			ok++
		} else if errors.Is(e, ErrConflict) {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatal(ok, conflict)
	}
}
