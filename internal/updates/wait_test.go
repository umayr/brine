package updates

import (
	"testing"
	"time"
)

func TestAgeIsFromTheRegistrysDateElseTheFirstSighting(t *testing.T) {
	x := newFixture(t, 1)
	x.fake.state, x.fake.digest = available, "sha256:two"
	x.checkAll()
	const ref = "nginx:alpine"
	since, published, ok := x.Age(ref, "sha256:two")
	if !ok || published || !since.Equal(x.clock) {
		t.Fatal(since, published, ok)
	}
	if x.fake.asked[0].GetWantMade() {
		t.Fatal("a date was asked for with no wait")
	}
	// It survives a restart and the checks being turned off.
	x.after(Interval + Spread)
	if err := x.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	x.open()
	if again, _, ok := x.Age(ref, "sha256:two"); !ok || !again.Equal(since) {
		t.Fatal(again, ok)
	}
	for made, want := range map[time.Time]bool{
		since.Add(-48 * time.Hour):                  true,
		since.Add(48 * time.Hour):                   false,
		time.Date(1970, 1, 1, 0, 0, 1, 0, time.UTC): false,
		time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC): false,
	} {
		x.see(ref, "sha256:two", x.clock, true, made.Unix())
		if at, published, _ := x.Age(ref, "sha256:two"); published != want || want && !at.Equal(made) || !want && !at.Equal(since) {
			t.Error(made, at, published)
		}
	}
	if got := x.dated("docker.io/library/nginx:1"); len(got) != 1 || got[0] != "sha256:two" {
		t.Fatal(got)
	}
	x.clock = x.clock.Add(seenKept + time.Hour)
	x.prune(x.fake.stacks)
	if _, _, ok := x.Age(ref, "sha256:two"); ok {
		t.Fatal("kept for ever")
	}
}

func TestTheDefaultWaitIsBoundedAndKept(t *testing.T) {
	x := newFixture(t, 0)
	for _, bad := range []int{-1, MaxWaitDays + 1} {
		if x.SetDefaultWait(bad) == nil {
			t.Error("accepted", bad)
		}
	}
	if err := x.SetDefaultWait(3); err != nil {
		t.Fatal(err)
	}
	x.open()
	if x.DefaultWait() != 3 {
		t.Fatal(x.DefaultWait())
	}
}

func TestRememberedOffers(t *testing.T) {
	n := func(tag string) Newer { return Newer{Step: "patch", Tag: tag, Digest: "d" + tag} }
	past := remember(nil, []Newer{n("1")}, nil, nil)
	past = remember(past, []Newer{n("2")}, nil, []string{"1"})
	if len(past) != 1 || past[0].Tag != "2" {
		t.Fatal("a tag asked for and not listed is gone", past)
	}
	for i := range maxPast + 5 {
		past = remember(past, []Newer{n("v" + time.Duration(i).String())}, nil, nil)
	}
	if len(past) != maxPast {
		t.Fatal(len(past))
	}
}
