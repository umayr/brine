package preflight

import (
	"strings"
	"testing"

	"github.com/umayr/dill/internal/config"
)

// Evidence for #16. The input and selection digests that previews return are
// plain SHA-256 (domain-separated, not keyed) over data that includes
// environment values: the original service config hash, and for a live
// container its full environment. They never contain a value as text, but they
// are testable offline for a low-entropy value. This records the fact; it does
// not endorse it.
func TestPreviewDigestsHideValuesButAreUnkeyed(t *testing.T) {
	const value = "SENTINEL-DIGEST-2b7f40c9e1a8"
	live := syntheticLive()
	live.Env = map[string]string{"DB_PASSWORD": value}
	got, err := ContainerDigest("synthetic", "web", "synthetic_web", live)
	if err != nil || !ValidDigest(got) || strings.Contains(got, value) {
		t.Fatalf("digest %q: %v", got, err)
	}
	var found string
	for _, guess := range []string{"hunter2", "password", value} {
		trial := syntheticLive()
		trial.Env = map[string]string{"DB_PASSWORD": guess}
		if d, _ := ContainerDigest("synthetic", "web", "synthetic_web", trial); d == got {
			found = guess
		}
	}
	if found != value {
		t.Fatalf("expected the live digest to be testable offline, found %q", found)
	}
}

func TestEffectiveInputDigestFollowsEnvironmentThroughConfigHash(t *testing.T) {
	const image = "sha256:" + "4444444444444444444444444444444444444444444444444444444444444444"
	digestFor := func(value string) (Input, string) {
		cfg := &config.DillConfig{Name: "synthetic", Engine: "docker", Services: map[string]*config.Service{
			"web": {Image: "synthetic:1", PullPolicy: "never", Environment: map[string]string{"DB_PASSWORD": value}},
		}}
		in, err := ConfigInput(cfg, "synthetic", "up", EffectiveFlags{TimeoutNanos: 1, EffectivePullPolicy: "never", CallerSource: "cli"}, map[string]string{"web": image})
		if err != nil {
			t.Fatal(err)
		}
		d, err := in.Digest()
		if err != nil {
			t.Fatal(err)
		}
		return in, d
	}
	in, a := digestFor("SENTINEL-INPUT-7c1d9e30")
	_, b := digestFor("SENTINEL-INPUT-7c1d9e31")
	if a == b {
		t.Fatal("a changed environment value did not change the input digest")
	}
	if _, again := digestFor("SENTINEL-INPUT-7c1d9e30"); again != a {
		t.Fatal("input digest is not deterministic; it is not keyed per host")
	}
	for _, s := range in.Services {
		if strings.Contains(s.DesiredConfigHash, "SENTINEL") || strings.Contains(a, "SENTINEL") {
			t.Fatal("a value appears in the input")
		}
	}
}
