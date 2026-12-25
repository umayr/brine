package plan

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// --- diffPorts ---

func pb(published, target, proto, hostIP string) config.PortBinding {
	return config.PortBinding{Published: published, Target: target, Protocol: proto, HostIP: hostIP}
}

func TestDiffPorts_noDiff(t *testing.T) {
	desired := []config.PortBinding{pb("8080", "80", "tcp", "")}
	live := []config.PortBinding{pb("8080", "80", "tcp", "")}
	if diffs := diffPorts(desired, live); len(diffs) != 0 {
		t.Errorf("expected no diffs, got %+v", diffs)
	}
}

func TestDiffPorts_added(t *testing.T) {
	desired := []config.PortBinding{pb("8080", "80", "tcp", "")}
	live := []config.PortBinding{}
	diffs := diffPorts(desired, live)
	if len(diffs) != 1 || diffs[0].Before != "" {
		t.Errorf("expected 1 add diff, got %+v", diffs)
	}
}

func TestDiffPorts_removed(t *testing.T) {
	desired := []config.PortBinding{}
	live := []config.PortBinding{pb("8080", "80", "tcp", "")}
	diffs := diffPorts(desired, live)
	if len(diffs) != 1 || diffs[0].After != "" {
		t.Errorf("expected 1 remove diff, got %+v", diffs)
	}
}

func TestDiffPorts_changed(t *testing.T) {
	desired := []config.PortBinding{pb("9090", "80", "tcp", "")}
	live := []config.PortBinding{pb("8080", "80", "tcp", "")}
	diffs := diffPorts(desired, live)
	if len(diffs) != 1 {
		t.Errorf("expected 1 change diff, got %+v", diffs)
	}
}

func TestDiffPorts_multipleBindings(t *testing.T) {
	desired := []config.PortBinding{pb("8080", "80", "tcp", "127.0.0.1"), pb("9090", "80", "tcp", "127.0.0.1")}
	live := []config.PortBinding{desired[1], desired[0]}
	if diffs := diffPorts(desired, live); len(diffs) != 0 {
		t.Fatalf("reordered bindings should match: %+v", diffs)
	}
	if diffs := diffPorts(desired, live[:1]); len(diffs) != 1 || diffs[0].After != "127.0.0.1:8080->80" {
		t.Fatalf("missing binding not reported: %+v", diffs)
	}
	if diffs := diffPorts(desired[:1], live); len(diffs) != 1 || diffs[0].Before != "127.0.0.1:9090->80" {
		t.Fatalf("extra binding not reported: %+v", diffs)
	}
}

// Host IP normalisation: "" should equal "0.0.0.0" and "::"
func TestDiffPorts_hostIPNormalization(t *testing.T) {
	desired := []config.PortBinding{pb("8080", "80", "tcp", "")}
	live := []config.PortBinding{pb("8080", "80", "tcp", "0.0.0.0")}
	if diffs := diffPorts(desired, live); len(diffs) != 0 {
		t.Errorf("expected no diffs for 0.0.0.0 vs empty host, got %+v", diffs)
	}

	live2 := []config.PortBinding{pb("8080", "80", "tcp", "::")}
	if diffs := diffPorts(desired, live2); len(diffs) != 0 {
		t.Errorf("expected no diffs for :: vs empty host, got %+v", diffs)
	}
}

func TestDiffPorts_dynamicPublishedPort(t *testing.T) {
	for _, tc := range []struct {
		name          string
		desired, live []config.PortBinding
		wantDiff      bool
	}{
		{"allocated", []config.PortBinding{pb("0", "80", "tcp", "127.0.0.1")}, []config.PortBinding{pb("54321", "80", "tcp", "127.0.0.1")}, false},
		{"missing", []config.PortBinding{pb("0", "80", "tcp", "127.0.0.1")}, nil, true},
		{"wrong interface", []config.PortBinding{pb("0", "80", "tcp", "127.0.0.1")}, []config.PortBinding{pb("54321", "80", "tcp", "0.0.0.0")}, true},
		{"fixed and dynamic", []config.PortBinding{pb("0", "80", "tcp", ""), pb("1234", "80", "tcp", "0.0.0.0")}, []config.PortBinding{pb("1234", "80", "tcp", "0.0.0.0"), pb("1235", "80", "tcp", "::")}, false},
		{"dual stack same allocation", []config.PortBinding{pb("0", "80", "tcp", "")}, []config.PortBinding{pb("1234", "80", "tcp", "0.0.0.0"), pb("1234", "80", "tcp", "::")}, false},
		{"dual stack different allocations", []config.PortBinding{pb("0", "80", "tcp", "")}, []config.PortBinding{pb("1234", "80", "tcp", "0.0.0.0"), pb("1235", "80", "tcp", "::")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diffs := diffPorts(tc.desired, tc.live)
			if (len(diffs) != 0) != tc.wantDiff {
				t.Fatalf("diffs = %+v, want drift %v", diffs, tc.wantDiff)
			}
		})
	}
}

func TestDiffPorts_fixedAndDynamicDualStackPermutations(t *testing.T) {
	desired := []config.PortBinding{pb("0", "80", "tcp", ""), pb("1234", "80", "tcp", "")}
	live := []config.PortBinding{pb("1234", "80", "tcp", "0.0.0.0"), pb("1234", "80", "tcp", "::"), pb("54321", "80", "tcp", "0.0.0.0"), pb("54321", "80", "tcp", "::")}
	var permute func(int)
	permute = func(n int) {
		if n == len(live) {
			for pass := 0; pass < 2; pass++ {
				if diffs := diffPorts(desired, live); len(diffs) != 0 {
					t.Fatalf("desired=%+v live=%+v diffs=%+v", desired, live, diffs)
				}
				desired[0], desired[1] = desired[1], desired[0]
			}
			return
		}
		for i := n; i < len(live); i++ {
			live[n], live[i] = live[i], live[n]
			permute(n + 1)
			live[n], live[i] = live[i], live[n]
		}
	}
	permute(0)
	mixedDesired := append(append([]config.PortBinding{}, desired...), pb("2345", "80", "tcp", "127.0.0.1"))
	mixedLive := append(append([]config.PortBinding{}, live...), pb("2345", "80", "tcp", "127.0.0.1"))
	var permuteLive func(int)
	permuteLive = func(n int) {
		if n == len(mixedLive) {
			if diffs := diffPorts(mixedDesired, mixedLive); len(diffs) != 0 {
				t.Fatalf("mixed desired=%+v live=%+v diffs=%+v", mixedDesired, mixedLive, diffs)
			}
			return
		}
		for i := n; i < len(mixedLive); i++ {
			mixedLive[n], mixedLive[i] = mixedLive[i], mixedLive[n]
			permuteLive(n + 1)
			mixedLive[n], mixedLive[i] = mixedLive[i], mixedLive[n]
		}
	}
	var permuteDesired func(int)
	permuteDesired = func(n int) {
		if n == len(mixedDesired) {
			permuteLive(0)
			return
		}
		for i := n; i < len(mixedDesired); i++ {
			mixedDesired[n], mixedDesired[i] = mixedDesired[i], mixedDesired[n]
			permuteDesired(n + 1)
			mixedDesired[n], mixedDesired[i] = mixedDesired[i], mixedDesired[n]
		}
	}
	permuteDesired(0)
	// Different allocated ports are not a dual-stack pair.
	if diffs := diffPorts(desired[:1], []config.PortBinding{pb("54321", "80", "tcp", "0.0.0.0"), pb("54322", "80", "tcp", "::")}); len(diffs) == 0 {
		t.Fatal("different host ports collapsed")
	}
}

func TestDiffPorts_explicitAddressFamilies(t *testing.T) {
	v4 := pb("8080", "80", "tcp", "0.0.0.0")
	v6 := pb("8080", "80", "tcp", "::")
	if diffs := diffPorts([]config.PortBinding{v4}, []config.PortBinding{v6}); len(diffs) == 0 {
		t.Fatal("explicit IPv4 binding matched IPv6")
	}
	if diffs := diffPorts([]config.PortBinding{pb("8080", "80", "tcp", "")}, []config.PortBinding{v4, v6}); len(diffs) != 0 {
		t.Fatalf("dual-stack default binding: %+v", diffs)
	}
}

// Image EXPOSE ports (no Published) should not be reported as removed.
func TestDiffPorts_imageExposeNotReported(t *testing.T) {
	desired := []config.PortBinding{}
	live := []config.PortBinding{pb("", "80", "tcp", "")} // no host binding
	if diffs := diffPorts(desired, live); len(diffs) != 0 {
		t.Errorf("expected no diffs for image EXPOSE port, got %+v", diffs)
	}
}

// --- diffVolumes ---

func vm(t, src, target string, ro bool) config.VolumeMount {
	return config.VolumeMount{Type: t, Source: src, Target: target, ReadOnly: ro}
}

func TestDiffVolumes_noDiff(t *testing.T) {
	desired := []config.VolumeMount{vm("volume", "mydata", "/data", false)}
	live := []config.VolumeMount{vm("volume", "mydata", "/data", false)}
	if diffs := diffVolumes(desired, live); len(diffs) != 0 {
		t.Errorf("expected no diffs, got %+v", diffs)
	}
}

func TestDiffVolumes_added(t *testing.T) {
	desired := []config.VolumeMount{vm("volume", "mydata", "/data", false)}
	live := []config.VolumeMount{}
	diffs := diffVolumes(desired, live)
	if len(diffs) != 1 || diffs[0].Before != "" {
		t.Errorf("expected 1 add diff, got %+v", diffs)
	}
}

func TestDiffVolumes_typeChanged(t *testing.T) {
	desired := []config.VolumeMount{vm("bind", "/host", "/data", false)}
	live := []config.VolumeMount{vm("volume", "mydata", "/data", false)}
	diffs := diffVolumes(desired, live)
	if len(diffs) != 1 {
		t.Errorf("expected 1 diff for type change, got %+v", diffs)
	}
}

// --- normalizeRestart ---

func TestNormalizeRestart(t *testing.T) {
	if normalizeRestart("") != "no" {
		t.Error("empty should normalize to 'no'")
	}
	if normalizeRestart("no") != "no" {
		t.Error("'no' should normalize to 'no'")
	}
	if normalizeRestart("always") != "always" {
		t.Error("'always' should be unchanged")
	}
	if normalizeRestart("unless-stopped") != "unless-stopped" {
		t.Error("'unless-stopped' should be unchanged")
	}
}

// --- normalizeNetworkMode ---

func TestNormalizeNetworkMode(t *testing.T) {
	if normalizeNetworkMode("") != "" {
		t.Error("empty should normalize to empty")
	}
	if normalizeNetworkMode("bridge") != "" {
		t.Error("'bridge' should normalize to empty")
	}
	if normalizeNetworkMode("default") != "" {
		t.Error("'default' should normalize to empty")
	}
	if normalizeNetworkMode("host") != "host" {
		t.Error("'host' should be unchanged")
	}
}

func TestDiffConfigs_redactsEveryEnvValue(t *testing.T) {
	svc := &config.Service{
		Image: "busybox:1.36",
		Environment: map[string]string{
			"DB_PASSWORD": "new-secret",
			"PUBLIC":      "new-value",
		},
	}
	live := &orchestrator.LiveConfig{
		Image: "busybox:1.36",
		Env: map[string]string{
			"DB_PASSWORD": "old-secret",
			"PUBLIC":      "old-value",
		},
	}
	diffs, err := diffConfigs("web", svc, live, "", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	seenSecret := false
	seenPublic := false
	for _, d := range diffs {
		switch d.Field {
		case "env.DB_PASSWORD":
			seenSecret = true
			if d.Before != "[redacted]" || d.After != "[redacted]" {
				t.Fatalf("secret diff not redacted: %+v", d)
			}
		case "env.PUBLIC":
			seenPublic = true
			if d.Before != "[redacted]" || d.After != "[redacted]" {
				t.Fatalf("public diff not redacted: %+v", d)
			}
		}
	}
	if !seenSecret || !seenPublic {
		t.Fatalf("missing expected diffs: %+v", diffs)
	}
}

func TestDiffConfigs_emptyEnvironmentRequiresPresence(t *testing.T) {
	svc := &config.Service{Image: "busybox", Environment: map[string]string{"EMPTY": ""}}
	for _, tc := range []struct {
		name string
		env  map[string]string
		want bool
	}{
		{"missing", map[string]string{}, true},
		{"empty", map[string]string{"EMPTY": ""}, false},
		{"nonempty", map[string]string{"EMPTY": "value"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			diffs, err := diffConfigs("app", svc, &orchestrator.LiveConfig{Image: "busybox", Env: tc.env}, "", "test")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range diffs {
				if d.Field == "env.EMPTY" {
					found = true
				}
			}
			if found != tc.want {
				t.Fatalf("diffs = %+v, want env diff %v", diffs, tc.want)
			}
		})
	}
}

// --- isNotFound ---

func TestIsNotFound(t *testing.T) {
	err := fmt.Errorf("%w: mycontainer", orchestrator.ErrNotFound)
	if !isNotFound(err) {
		t.Error("expected isNotFound=true for wrapped ErrNotFound")
	}
	if isNotFound(errors.New("some other error")) {
		t.Error("expected isNotFound=false for unrelated error")
	}
	if isNotFound(nil) {
		t.Error("expected isNotFound=false for nil")
	}
}

func TestDiffConfigs_imageIDChanged(t *testing.T) {
	svc := &config.Service{Image: "app:latest"}
	live := &orchestrator.LiveConfig{Image: "app:latest", ImageID: "sha256:aaaaaaaaaaaaaaaa"}
	diffs, err := diffConfigs("app", svc, live, "sha256:bbbbbbbbbbbbbbbb", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	var found *FieldDiff
	for i := range diffs {
		if diffs[i].Field == "image_id" {
			found = &diffs[i]
		}
	}
	if found == nil {
		t.Fatalf("expected image_id diff, got %+v", diffs)
	}
	if found.Before != "aaaaaaaaaaaa" || found.After != "bbbbbbbbbbbb" {
		t.Fatalf("unexpected image_id diff: %+v", found)
	}
}

func TestDiffConfigs_imageIDSame(t *testing.T) {
	svc := &config.Service{Image: "app:latest"}
	live := &orchestrator.LiveConfig{Image: "app:latest", ImageID: "sha256:aaaaaaaaaaaaaaaa"}
	diffs, err := diffConfigs("app", svc, live, "aaaaaaaaaaaaaaaa", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range diffs {
		if d.Field == "image_id" {
			t.Fatalf("unexpected image_id diff: %+v", d)
		}
	}
}

func TestDiffConfigs_imageIDMissingLocally(t *testing.T) {
	svc := &config.Service{Image: "app:latest"}
	live := &orchestrator.LiveConfig{Image: "app:latest", ImageID: "sha256:aaaaaaaaaaaaaaaa"}
	diffs, err := diffConfigs("app", svc, live, "", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range diffs {
		if d.Field == "image_id" {
			t.Fatalf("unexpected image_id diff with no local image: %+v", d)
		}
	}
}

func TestDiffConfigs_imageNameChangedWins(t *testing.T) {
	svc := &config.Service{Image: "app:v2"}
	live := &orchestrator.LiveConfig{Image: "app:v1", ImageID: "sha256:aaaaaaaaaaaaaaaa"}
	diffs, err := diffConfigs("app", svc, live, "sha256:bbbbbbbbbbbbbbbb", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	seenImage := false
	for _, d := range diffs {
		if d.Field == "image" {
			seenImage = true
		}
		if d.Field == "image_id" {
			t.Fatalf("image_id should not be reported when the image name changed: %+v", diffs)
		}
	}
	if !seenImage {
		t.Fatalf("expected image diff, got %+v", diffs)
	}
}

func TestDiffConfigs_stackScopedVolumeMatches(t *testing.T) {
	svc := &config.Service{
		Image:           "app:latest",
		BaseDir:         "/tmp",
		DeclaredVolumes: map[string]config.VolumeDeclaration{"data": {Ownership: config.VolumeManaged}},
		Mounts:          []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"data","target":"/data"}`)},
	}
	live := &orchestrator.LiveConfig{
		Image:   "app:latest",
		Volumes: []config.VolumeMount{{Type: "volume", Source: "app_data", Target: "/data"}},
	}
	diffs, err := diffConfigs("app", svc, live, "", "app")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range diffs {
		if d.Field == "volume./data" {
			t.Fatalf("stack-scoped volume reported as a diff: %+v", d)
		}
	}
}

func TestDiffConfigs_externalVolumeMatches(t *testing.T) {
	svc := &config.Service{
		Image:           "app:latest",
		BaseDir:         "/tmp",
		DeclaredVolumes: map[string]config.VolumeDeclaration{"shared": {Ownership: config.VolumeExternal, Name: "shared"}},
		Mounts:          []json.RawMessage{json.RawMessage(`{"type":"volume","volume":"shared","target":"/data"}`)},
	}
	live := &orchestrator.LiveConfig{
		Image:   "app:latest",
		Volumes: []config.VolumeMount{{Type: "volume", Source: "shared", Target: "/data"}},
	}
	diffs, err := diffConfigs("app", svc, live, "", "app")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range diffs {
		if d.Field == "volume./data" {
			t.Fatalf("external volume reported as a diff: %+v", d)
		}
	}
}

// A rotated environment value must produce an update even though its diff is
// redacted; the diff never shows either value.
func TestDiffConfigs_rotatedSensitiveEnvUpdatesWithoutValues(t *testing.T) {
	svc := &config.Service{Image: "busybox:1.36", Environment: map[string]string{"APP_TOKEN": "fake-env-value-2"}}
	live := &orchestrator.LiveConfig{Image: "busybox:1.36", Env: map[string]string{"APP_TOKEN": "fake-env-value-1"}}
	diffs, err := diffConfigs("web", svc, live, "", "test-stack")
	if err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || diffs[0].Field != "env.APP_TOKEN" {
		t.Fatalf("rotation not detected: %+v", diffs)
	}
	if strings.Contains(diffs[0].Before+diffs[0].After, "fake-env-value") {
		t.Fatalf("diff exposes a value: %+v", diffs[0])
	}
}

// A changed port is written the same way on both sides; a changed address shows.
func TestPortChangeNotation(t *testing.T) {
	v4, v6 := pb("8092", "80", "tcp", "0.0.0.0"), pb("8092", "80", "tcp", "::")
	for _, tc := range []struct {
		desired config.PortBinding
		live    []config.PortBinding
		before  string
		rows    int
	}{
		{pb("8093", "80", "tcp", ""), []config.PortBinding{v4}, "8092->80", 1},
		{pb("8093", "80", "tcp", ""), []config.PortBinding{v4, v6}, "8092->80", 1},
		{pb("8093", "80", "tcp", ""), []config.PortBinding{v6}, ":::8092->80", 1},
		{pb("8093", "80", "tcp", ""), []config.PortBinding{pb("8092", "80", "tcp", "127.0.0.1")}, "127.0.0.1:8092->80", 1},
		{pb("8093", "80", "tcp", "127.0.0.1"), []config.PortBinding{v4}, "0.0.0.0:8092->80", 1},
	} {
		diffs := diffPorts([]config.PortBinding{tc.desired}, tc.live)
		if len(diffs) != tc.rows || diffs[0].Before != tc.before {
			t.Errorf("%+v over %+v: %+v", tc.desired, tc.live, diffs)
		}
	}
}

// diffConfigs is diffConfigsChecked for a service without secrets.
func diffConfigs(name string, svc *config.Service, live *orchestrator.LiveConfig, localImageID, stackName string) ([]FieldDiff, error) {
	return diffConfigsChecked(name, svc, live, localImageID, stackName, "", nil)
}
