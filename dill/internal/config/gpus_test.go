package config

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestGPUForms(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]struct{ out, text string }{
		`"all"`:                           {`"all"`, "all"},
		`2`:                               {`2`, "2"},
		`["GPU-3a23c669-1f69","0","1:0"]`: {`["0","1:0","GPU-3a23c669-1f69"]`, "device=0,1:0,GPU-3a23c669-1f69"},
	} {
		var g GPUs
		if err := json.Unmarshal([]byte(in), &g); err != nil {
			t.Fatal(in, err)
		}
		if out, err := json.Marshal(g); err != nil || string(out) != want.out || g.String() != want.text {
			t.Errorf("%s: %s %s %v", in, out, g, err)
		}
	}
	for _, in := range []string{`"some"`, `"2"`, `0`, `-1`, `129`, `1.5`, `true`, `{}`, `[]`, `["0","0"]`, `["all"]`, `[0]`, `["../0"]`, `["0\n"]`} {
		err := validateJSONFixture(`{"services":{"app":{"image":"x","restart":"no","pullPolicy":"missing","gpus":` + in + `}}}`)
		if err == nil || !strings.Contains(err.Error(), "gpus") {
			t.Errorf("%s: %v", in, err)
		}
	}
	if err := (GPUs{Count: 1, IDs: []string{"0"}}).Validate(); err == nil {
		t.Error("a number and names were accepted")
	}
}

// The hash of a service without GPUs, taken before gpus was added, stays.
func TestGPUHash(t *testing.T) {
	t.Parallel()
	svc := func(gpus *GPUs) *Service {
		return &Service{Image: "app", Devices: []Device{{HostPath: "/dev/dri"}}, GPUs: gpus}
	}
	const before = "293b1cff94a38088eddc0917ab32486eed1242427c16a2cafe81127c8f7b9ae1"
	if got := hashOf(t, svc(nil)); got != before {
		t.Fatalf("hash of an unchanged service moved: %s", got)
	}
	seen := map[string]bool{before: true}
	for _, g := range []GPUs{{Count: AllGPUs}, {Count: 1}, {IDs: []string{"0"}}} {
		h := hashOf(t, svc(&g))
		if seen[h] {
			t.Errorf("%s does not change the hash", g)
		}
		seen[h] = true
	}
}

func TestGPUsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	for body, want := range map[string]string{
		`gpus = "all"`:                      "all",
		`gpus = 2`:                          "2",
		`gpus { "GPU-3a23c669-1f69"; "0" }`: "device=0,GPU-3a23c669-1f69",
	} {
		svc, err := pklService(t, body)
		if err != nil || svc.GPUs == nil || svc.GPUs.String() != want {
			t.Errorf("%s: %+v %v", body, svc, err)
		}
	}
	if svc, err := pklService(t, ""); err != nil || svc.GPUs != nil {
		t.Errorf("GPUs unasked: %+v %v", svc, err)
	}
	// What is refused is said in words, not as a violated constraint.
	for body, want := range map[string]string{
		`gpus = 0`:          "gpus: 0 is not a number of GPUs",
		`gpus {}`:           "gpus names no GPU",
		`gpus { "0"; "0" }`: "gpus names a GPU twice",
		`gpus { 0 }`:        "gpus: 0 is not the name of a GPU",
		`gpus { "all" }`:    "gpus: all is not the name of a GPU",
		`gpus = "some"`:     `"all" | Int`,
	} {
		if _, err := pklService(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
}
