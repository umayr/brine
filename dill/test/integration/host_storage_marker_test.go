//go:build integration

package integration

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// A mount without the marker the recipe expects declines an Up before anything
// is changed: no file is shipped, no volume made, no container touched.
func TestHostApplyStorageMarker(t *testing.T) {
	f := newApplyFixture(t)
	shared := func() string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return dir
	}
	nas, bindRoot := shared(), shared()
	marker := filepath.Join(nas, ".dill-storage")
	put := func(content string) {
		t.Helper()
		if err := os.RemoveAll(marker); err != nil {
			t.Fatal(err)
		}
		if content == "" {
			return
		}
		if err := os.WriteFile(marker, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	const volume = "-marked"
	t.Cleanup(func() { _, _ = runEngineRaw(t, f.env, "volume", "rm", "-f", f.stack+volume) })
	recipe := func(value, expect, volumeExpect, extra, more string) {
		f.recipeWith(`volumes { ["db"] { name = "`+f.stack+volume+`"; `+volumeExpect+` } }; `+extra, map[string]string{
			"web": `image = "` + applyImage + `"; stopGracePeriod = 1.s; command = List("sleep", "300"); environment { ["V"] = "` + value + `" }
  mounts { new BindMount { source = "./app.conf"; target = "/etc/app.conf"; readOnly = true } new BindMount { source = "` + nas + `"; target = "/data"; ` + expect + ` } ` + more + ` }`})
		if err := os.WriteFile(filepath.Join(f.root, "app.conf"), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const expect = `expect = new StorageMarker { id = "nas" }`
	request := func() host.Request {
		r := f.request()
		r.Recipe.BindRoot, r.Recipe.ShipBinds = bindRoot, true
		return r
	}
	succeed := func() {
		t.Helper()
		r := request()
		if res, err := f.apply(r, f.plan(r)); err != nil || res.Outcome != host.OutcomeSucceeded {
			t.Fatal(err, failureDetail(err), res)
		}
	}
	container := func() string {
		t.Helper()
		return strings.TrimSpace(runEngine(t, f.env, "inspect", "--format", "{{.Id}} {{.State.Status}}", f.stack+"_web"))
	}
	shipped := func() string {
		b, _ := os.ReadFile(filepath.Join(bindRoot, "app.conf"))
		return string(b)
	}
	// refused applies a reviewed plan after lose, and wants nothing changed.
	refused := func(name string, lose func(), want ...string) {
		t.Helper()
		before, file := container(), shipped()
		r := request()
		p := f.plan(r)
		if !slices.ContainsFunc(p.Checks, func(c host.Check) bool { return c.ID == host.CheckStorage && c.Status == host.CheckDeferred }) {
			t.Fatal(name, "the plan doesn't say it will be checked:", p.Checks)
		}
		if lose != nil {
			lose()
		}
		res, err := f.apply(r, p)
		var failure *host.Error
		if res.Outcome != host.OutcomeDeclined || !errors.As(err, &failure) || failure.Reason != host.ReasonCheckFailed || len(failure.Checks) != len(want) {
			t.Fatal(name, err, failureDetail(err), res)
		}
		for i, text := range want {
			if c := failure.Checks[i]; c.ID != host.CheckStorage || c.Status != host.CheckFail || c.Remedy == "" || !strings.Contains(c.Detail, text) {
				t.Fatal(name, "want", text, "got", failure.Checks)
			}
		}
		if after := container(); after != before {
			t.Fatal(name, "container", before, "became", after)
		}
		if now := shipped(); now != file {
			t.Fatal(name, "a file was shipped:", now)
		}
		if left := runEngine(t, f.env, "ps", "-aq", "--filter", "label=dill.probe="+f.stack); strings.TrimSpace(left) != "" {
			t.Fatal(name, "probes left:", left)
		}
	}

	recipe("one", "", "", "", "")
	succeed()
	// An expectation alone changes nothing.
	recipe("one", expect, "", "", "")
	for _, c := range f.plan(request()).Changes {
		if c.Verb != host.VerbNone {
			t.Fatal("expect alone plans", c)
		}
	}

	recipe("two", expect, "", "", "")
	refused("missing", nil, "has no .dill-storage")
	put("other")
	refused("wrong", nil, "another ID than nas")
	put("nas")
	// A shared folder of a VM can list the file for a moment more, and then the
	// engine cannot open it.
	refused("lost after the review", func() { put("") }, ".dill-storage")
	if err := os.Mkdir(marker, 0o755); err != nil {
		t.Fatal(err)
	}
	refused("folder", nil, "not a small regular file")
	put("")
	if err := os.WriteFile(filepath.Join(nas, "real"), []byte("nas"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Out of the mount: Docker returns the link itself, Podman finds nothing.
	if err := os.Symlink("/outside/real", marker); err != nil {
		t.Fatal(err)
	}
	refused("link", nil, "")

	// Every failure is reported at once: the service, a volume that does not
	// exist and is not made, a hook job and a snapshot.
	put("")
	const db = ` new VolumeMount { volume = "db"; target = "/db" }`
	recipe("two", expect, `expect = new StorageMarker { id = "db"; file = "which" }`,
		`jobs { ["prepare"] { image = "`+applyImage+`"; command = List("true"); mounts { new BindMount { source = "`+nas+`"; target = "/in"; `+expect+` } } } };`,
		db+` }; hooks { beforeUp { new { job = "prepare" } } }
  snapshot { image = "`+applyImage+`"; save = List("true"); keep { count = 1 }; mounts { new BindMount { source = "`+nas+`"; target = "/backups"; `+expect+` } }`)
	refused("all", nil, "it has no .dill-storage", "it has no which", "job prepare: it has no .dill-storage", "snapshot: it has no .dill-storage")
	if _, err := runEngineRaw(t, f.env, "volume", "inspect", f.stack+volume); err == nil {
		t.Fatal("the check made the volume")
	}

	// With the markers there, it deploys.
	put("nas\n")
	recipe("two", expect, "", "", db)
	succeed()
	if shipped() != "two" {
		t.Fatal(shipped())
	}
	runEngine(t, f.env, "exec", f.stack+"_web", "sh", "-c", "echo db > /db/which")
	recipe("three", expect, `expect = new StorageMarker { id = "db"; file = "which" }`, "", db)
	succeed()
}
