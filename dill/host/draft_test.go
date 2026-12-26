//go:build linux || darwin

package host_test

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

const draftRecipe = `amends "../dill.pkl"
name = "app"; engine = "docker"; secrets { "db" }
services {
  ["web"] {
    image = "busybox:" + read("env:VERSION")
    restart = "no"
    privileged = true
    mounts { ["/data"] = new BindMount { source = "./data" } }
    secrets { ["db"] {} }
  }
}
`

// Planning a draft names the secret file that is missing, gives nothing to
// apply, and changes neither the engine nor the host.
func TestPlanDraft(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, draftRecipe, nil)
	request := r.request()
	request.AllowPrivileged = true
	_, err := r.h.Plan(context.Background(), request)
	refusedWith(t, err, host.ReasonSecretFileUnavailable)

	request.Draft = true
	r.engine.arm(0, "")
	plan, err := r.h.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err, detailOf(err))
	}
	if !slices.Equal(plan.UncheckedSecrets, []string{"db"}) || plan.Digest != "" || planned(plan, "web") != host.VerbCreate {
		t.Fatalf("got %+v", plan)
	}
	if len(r.engine.log) == 0 {
		t.Fatal("the engine was not asked")
	}
	for _, call := range r.engine.log {
		if !strings.HasPrefix(call, "GET ") && !strings.HasPrefix(call, "HEAD ") {
			t.Errorf("planning a draft asked the engine to %s", call)
		}
	}
	if entries, err := os.ReadDir(r.bindRoot); err != nil || len(entries) != 0 {
		t.Errorf("planning a draft left %v in the bind folder: %v", entries, err)
	}
	// Whatever is sent as its digest, it is not applied.
	for _, digest := range []string{"", plan.Digest, "x", strings.Repeat("0", 64)} {
		_, err = r.h.Apply(context.Background(), host.ApplyRequest{RequestID: newID(), Request: request, Digest: digest}, nil)
		refusedWith(t, err, host.ReasonInvalidRequest)
	}
}

// Planning a draft leaves the host's state folder as it was. Planning the same
// recipe otherwise notes the image it names.
func TestPlanDraftNotesNoImage(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, draftRecipe, nil)
	state := func() map[string]string {
		t.Helper()
		files := map[string]string{}
		if err := filepath.WalkDir(r.h.StateDirForTest(), func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			data, err := os.ReadFile(path)
			files[path] = string(data)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return files
	}
	noted := func() bool {
		for path, data := range state() {
			if strings.HasPrefix(filepath.Base(path), "images-") && strings.Contains(data, "busybox:1") {
				return true
			}
		}
		return false
	}
	request := r.request()
	request.AllowPrivileged, request.Draft = true, true
	before := state()
	if _, err := r.h.Plan(context.Background(), request); err != nil {
		t.Fatal(err, detailOf(err))
	}
	if after := state(); !maps.Equal(before, after) || noted() {
		t.Errorf("the state folder had %v and has %v", before, after)
	}
	request.Draft = false
	_, err := r.h.Plan(context.Background(), request)
	refusedWith(t, err, host.ReasonSecretFileUnavailable)
	if !noted() {
		t.Errorf("the image is not noted: %v", state())
	}
}

// Another stack's container is refused by its name alone: nothing of what it
// runs is in the answer.
func TestPlanDraftOfAnotherStacksContainer(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, `amends "../dill.pkl"
engine = "docker"; services { ["web"] { image = "busybox:planted"; restart = "no"; containerName = "shared"; labels { ["planted"] = "label-value" } } }
`, nil)
	r.up()
	request := r.request()
	request.Stack, request.Draft = "other", true
	_, err := r.h.Plan(context.Background(), request)
	refusedWith(t, err, host.ReasonOwnershipConflict)
	if text := detailOf(err); strings.Contains(text, "planted") || strings.Contains(text, "label-value") {
		t.Fatal(text)
	}
}

func TestPlanDraftRefusals(t *testing.T) {
	t.Parallel()
	r := newUpRig(t, `amends "../dill.pkl"
engine = "docker"; services { ["web"] { image = read("https://127.0.0.1:1/x").text; restart = "no" } }
`, nil)
	draft := func(change func(*host.Request)) error {
		request := r.request()
		request.Draft = true
		change(&request)
		_, err := r.h.Plan(context.Background(), request)
		return err
	}
	err := draft(func(*host.Request) {})
	refusedWith(t, err, host.ReasonEvaluationFailed)
	if !strings.Contains(detailOf(err), "A recipe is read without the network") {
		t.Fatal(detailOf(err))
	}
	for name, change := range map[string]func(*host.Request){
		"stop":     func(q *host.Request) { q.Action, q.Recipe, q.Timeout = host.Stop, nil, 0 },
		"job":      func(q *host.Request) { q.Action, q.JobName = host.Job, "x" },
		"rollback": func(q *host.Request) { q.Rollback = true },
		"images":   func(q *host.Request) { q.Images = map[string]string{"web": "sha256:" + strings.Repeat("0", 64)} },
		"accept":   func(q *host.Request) { q.AcceptData = []string{"web"} },
		"skip":     func(q *host.Request) { q.SkipSnapshots = []string{"web"} },
	} {
		t.Run(name, func(t *testing.T) { refusedWith(t, draft(change), host.ReasonInvalidRequest) })
	}
}

func TestValidateListsNeeds(t *testing.T) {
	t.Parallel()
	contents, err := os.ReadFile("../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	needs := func(recipe string) []string {
		t.Helper()
		root := project(t, map[string]string{"dill.pkl": string(contents), "compose.pkl": "amends \"dill.pkl\"\n" + recipe})
		got := validate(t, root, "compose.pkl", nil, nil)
		if !got.Valid {
			t.Fatal(got.Reason, got.Detail)
		}
		var out []string
		for _, n := range got.Needs {
			if strings.Contains(n.Value, filepath.Base(root)) {
				t.Errorf("%q names the folder of the check", n.Value)
			}
			out = append(out, string(n.Kind)+"|"+n.Workload+"|"+n.Value)
		}
		return out
	}
	got := needs(`name = "app"; engine = "docker"
secrets { "db" }
volumes {
  ["plain"] {}
  ["theirs"] { ownership = "external"; engineName = "other_data" }
  ["nfs"] { driver = "local"; driverOptions { ["type"] = "none"; ["o"] = "bind"; ["device"] = "/etc" } }
}
jobs { ["migrate"] { image = "job:1"; command { "sh"; "-c"; "true" } } }
services {
  ["host"] { image = "a:1"; restart = "no"; network = "host"; pidMode = "host"; privileged = true }
  ["web"] {
    image = "b:1"
    restart = "no"
    capAdd { "SYS_ADMIN" }
    devices { new { hostPath = "/dev/dri" } }
    gpus { "0" }
    ports { ["web"] { target = 80; published = 8080 }; ["port-81"] { target = 81; published = 81; hostIp = "127.0.0.1" }; ["port-82"] { target = 82; published = 0 }; ["port-83"] { target = 83 } }
    hooks { beforeUp { ["migrate"] {} } }
    secrets { ["db"] {} }
    mounts {
      ["/a"] = new BindMount { source = "/var/run/docker.sock" }
      ["/b"] = new BindMount { source = "../../../../run/docker.sock"; readOnly = true }
      ["/c"] = new BindMount { source = "/var/run" }
      ["/d"] = new BindMount { source = "./data" }
      ["/e"] = new BindMount { source = "../other"; readOnly = true }
      ["/f"] = new BindMount { source = "/srv/media" }
      ["/g"] { volume = "plain" }
      ["/h"] { volume = "theirs" }
      ["/i"] { volume = "nfs" }
    }
  }
}`)
	want := []string{
		"capability|web|SYS_ADMIN",
		"device|web|/dev/dri (rwm)",
		"device|web|NVIDIA GPUs (device=0)",
		"engine-socket|web|../../../../run/docker.sock (read-only)",
		"engine-socket|web|/var/run",
		"engine-socket|web|/var/run/docker.sock",
		"external|web|volume other_data",
		"hook|web|before up: job migrate",
		"host-folder|web|../other (read-only)",
		"host-folder|web|./data",
		"host-folder|web|/etc",
		"host-folder|web|/srv/media",
		"host-network|host|",
		"host-pid|host|",
		"image|host|a:1",
		"image|job migrate|job:1",
		"image|web|b:1",
		"job|job migrate|sh -c true",
		"port|web|a port the engine picks for 82/tcp on every address",
		"port|web|port 8080/tcp on every address",
		"port|web|port 81/tcp on 127.0.0.1",
		"privileged|host|",
		"secret|web|db",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := needs(`engine = "docker"; services { ["web"] { image = "b:1"; restart = "no" } }`); !slices.Equal(got, []string{"image|web|b:1"}) {
		t.Fatal(got)
	}
}
