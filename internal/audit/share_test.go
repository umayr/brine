package audit

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// Accounts below owner have a share of the log each: neither pushes the others'
// entries out, a viewer cannot silence a deployer, and the shares hold after a
// restart.
func TestEachRoleBelowOwnerHasItsShare(t *testing.T) {
	dir := t.TempDir()
	s := Open(dir, MinMaxBytes)
	at := time.Now()
	send := func(actor, below string, n int) {
		for range n {
			s.Record(Entry{Time: at, Actor: actor, Below: below, Action: "stack.start", Result: ResultAccepted, Status: 200})
		}
	}
	held := func() map[string]int {
		page, err := s.Read("", 0, 10000)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int{}
		for _, e := range page.Entries {
			got[e.Actor]++
			if below, ok := map[string]string{"viewer": "as viewer", "deployer": "as deployer"}[e.Actor]; ok && !slices.Contains(e.Options, below) {
				t.Fatal("not marked:", e)
			}
		}
		return got
	}
	send("owner", "", 1)
	send("viewer", "viewer", 1000)
	first := held()["viewer"]
	if first == 0 || first == 1000 {
		t.Fatal("the viewer has no share:", first)
	}
	send("deployer", "deployer", 5)
	s = Open(dir, MinMaxBytes) // the shares are counted from the file
	send("viewer", "viewer", 100)
	if got := held(); got["owner"] != 1 || got["viewer"] != first || got["deployer"] != 5 {
		t.Fatal(got, "viewer had", first)
	}
}

// One account's refusals are limited by themselves.
func TestRefusalsAreLimitedByActor(t *testing.T) {
	s := Open(t.TempDir(), 0)
	refuse := func(actor string) {
		s.Record(Entry{Time: time.Now(), Actor: actor, Below: "viewer", Refusal: true, Action: "auth.refused", Result: ResultRefused, Status: 403})
	}
	for range 3 * anonymousBurst {
		refuse("loud")
	}
	refuse("quiet")
	page, err := s.Read("", 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	var loud, quiet int
	for _, e := range page.Entries {
		if strings.Contains(e.Actor, "loud") {
			loud++
		} else {
			quiet++
		}
	}
	if loud != anonymousBurst || quiet != 1 {
		t.Fatal(loud, quiet)
	}
}
