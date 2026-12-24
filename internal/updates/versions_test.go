package updates

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/internal/agentapi"
)

// versioned is a fixture whose stacks all run one tagged image.
func versioned(t *testing.T, stacks int, ref string) *fixture {
	x := newFixture(t, stacks)
	for name, d := range x.fake.deploys {
		d.Images = []Image{{Service: "web", Reference: ref}}
		x.fake.deploys[name] = d
	}
	x.fake.versions = &agentapi.CheckImageVersionsResponse{State: available, Source: "https://example.com/app",
		Newer: []*agentapi.NewerTag{{Step: "patch", Tag: "1.4.3", Digest: "sha256:next"}}}
	return x
}

func (x *fixture) checkAll() {
	x.after(0)
	x.after(firstSpread)
}

func TestVersionsAreListedOnceADayForAnImage(t *testing.T) {
	x := versioned(t, 20, "app:1.4.2")
	x.checkAll()
	if x.fake.listed != 1 {
		t.Fatal("stacks with one image listed it", x.fake.listed)
	}
	for _, s := range x.fake.stacks {
		r, _ := x.Result(s)
		v := r.Services[0].Versions
		if v == nil || v.State != Available || v.Newer[0].Tag != "1.4.3" || v.Source == "" {
			t.Fatalf("%+v", v)
		}
	}
	// Every six hours the digests are asked about; the tags are not.
	for range 3 {
		x.after(Interval + Spread)
	}
	if x.fake.listed != 1 || len(x.fake.asked) != 80 {
		t.Fatal(x.fake.listed, len(x.fake.asked))
	}
	x.after(Interval + Spread)
	if x.fake.listed != 2 {
		t.Fatal("not listed again after a day", x.fake.listed)
	}
	// The stacks' checks and the answer survive a restart.
	x.open()
	if r, _ := x.Result(x.fake.stacks[0]); r.Services[0].Versions.State != Available || x.fake.listed != 2 {
		t.Fatal(r, x.fake.listed)
	}
	if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil || x.fake.listed != 3 {
		t.Fatal("Check now asks", err, x.fake.listed)
	}
	if err := x.SetEnabled(false); err != nil || x.st.Versions != nil {
		t.Fatal("off keeps versions", err, x.st.Versions)
	}
}

func TestAListingThatIsRefusedIsLeftAlone(t *testing.T) {
	x := versioned(t, 3, "app:1.4.2")
	x.checkAll()
	x.fake.versions = &agentapi.CheckImageVersionsResponse{State: cannot, Reason: agentapi.UpdateReason_UPDATE_REASON_RATE_LIMITED}
	x.after(versionsEvery + Spread)
	if x.fake.listed != 2 {
		t.Fatal("one refusal stands for every stack", x.fake.listed)
	}
	r, _ := x.Result(x.fake.stacks[0])
	if v := r.Services[0].Versions; v.State != Available || len(v.Newer) != 1 {
		t.Fatalf("what was found before is gone: %+v", v)
	}
	x.after(time.Minute)
	if x.fake.listed != 2 {
		t.Fatal("asked again while backing off", x.fake.listed)
	}
}

func TestVersionsThatCannotBeKnownAreSaidSo(t *testing.T) {
	for ref, want := range map[string]string{
		"app:2024-01-31": "the tag is a date or a build number",
		"app:3f9a1c2":    "the tag names a commit",
	} {
		x := versioned(t, 1, ref)
		x.checkAll()
		if v := x.service(t).Versions; x.fake.listed != 0 || v == nil || v.State != CannotTell || v.Reason != want {
			t.Fatalf("%s: %d %+v", ref, x.fake.listed, v)
		}
	}
	for _, ref := range []string{"app", "app:latest", "app@sha256:" + "0000000000000000000000000000000000000000000000000000000000000000"} {
		x := versioned(t, 1, ref)
		x.checkAll()
		if v := x.service(t).Versions; x.fake.listed != 0 || v != nil {
			t.Fatalf("%s: %d %+v", ref, x.fake.listed, v)
		}
	}
	x := versioned(t, 2, "app:1.4.2")
	x.fake.versionsErr = ErrUnsupported
	x.checkAll()
	if r, _ := x.Result(x.fake.stacks[0]); !r.NoVersions || r.Services[0].Versions != nil {
		t.Fatalf("older agent: %+v", r)
	}
	x = versioned(t, 1, "app:1.4.2")
	x.fake.versionsErr = ErrHost
	x.checkAll()
	if v := x.service(t).Versions; v.State != CannotTell || v.Reason != "not checked yet" {
		t.Fatalf("%+v", v)
	}
}

// A saved login the registry refused is not tried on the tags as well, and a
// changed login forgets what was listed with the old one.
func TestListingsAndSavedLogins(t *testing.T) {
	x := versioned(t, 1, "ghcr.io/acme/app:1.4.2")
	x.fake.state, x.fake.reason = cannot, loginRefused
	x.checkAll()
	if x.fake.listed != 0 {
		t.Fatal("listed with a refused login")
	}
	x = versioned(t, 1, "ghcr.io/acme/app:1.4.2")
	x.checkAll()
	x.LoginChanged("docker.io")
	if len(x.st.Versions) != 1 {
		t.Fatal("another registry's login forgot the listing")
	}
	x.LoginChanged("ghcr.io")
	if len(x.st.Versions) != 0 {
		t.Fatal("the listing of the old login is kept")
	}
}

func TestEachLaterVersionIsPublishedOnce(t *testing.T) {
	x := versioned(t, 1, "app:1.4.2")
	var published []string
	publish := func(_ context.Context, _ Stack, version string) error {
		published = append(published, version)
		return nil
	}
	x.PublishVersion = publish
	x.checkAll()
	x.after(Interval + Spread)
	x.open()
	x.PublishVersion = publish
	x.fake.versions.Newer = append(x.fake.versions.Newer, &agentapi.NewerTag{Step: "minor", Tag: "1.5.0"})
	if err := x.Check(context.Background(), x.fake.stacks[0]); err != nil {
		t.Fatal(err)
	}
	if want := []string{"docker.io/library/app:1.4.3", "docker.io/library/app:1.5.0"}; !slices.Equal(published, want) {
		t.Fatal(published)
	}
}
