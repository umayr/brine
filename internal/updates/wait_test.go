package updates

import (
	"testing"
	"time"
)

func TestFirstSeenIsKept(t *testing.T) {
	x := newFixture(t, 1)
	// Also of what is current, and with no rule that waits.
	x.fake.digest = "sha256:two"
	x.checkAll()
	const ref = "nginx:alpine"
	first := x.clock
	// It survives a later sighting, the checks being turned off and a restart.
	x.fake.state = available
	x.after(Interval + Spread)
	if err := x.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	x.open()
	if at := x.FirstSeen(ref, "sha256:two"); !at.Equal(first) {
		t.Fatal(at, first)
	}
	if at := x.FirstSeen(ref, "sha256:other"); !at.Equal(x.clock) {
		t.Fatal("a digest never seen is old", at)
	}
	x.clock = x.clock.Add(seenKept + time.Hour)
	x.prune(x.fake.stacks)
	if len(x.st.Seen) != 0 {
		t.Fatal("kept for ever", x.st.Seen)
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
	past := remember(nil, []Newer{n("1")}, nil)
	// Asked for and answered, with no step, it is still listed as what it was.
	past = remember(past, []Newer{n("2"), {Tag: "1", Digest: "d1"}}, []string{"1"})
	if len(past) != 2 || past[0].Step != "patch" || !past[0].Listed || !past[1].Listed {
		t.Fatal(past)
	}
	past = remember(past, []Newer{n("3")}, []string{"1"})
	if len(past) != 2 || past[0].Tag != "2" || past[0].Listed {
		t.Fatal("a tag asked for and not listed is gone, and one not asked for is not confirmed", past)
	}
	for i := range maxPast + 5 {
		past = remember(past, []Newer{n("v" + time.Duration(i).String())}, nil)
	}
	if len(past) != maxPast {
		t.Fatal(len(past))
	}
}
