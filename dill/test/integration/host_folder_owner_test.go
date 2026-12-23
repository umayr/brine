//go:build integration

package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"
)

// The plan warns that the image's user cannot write the data folder Dill will
// make, and a mount that names an owner gets the folder made for them.
func TestHostShipBindsFolderOwner(t *testing.T) {
	image := fmt.Sprintf("localhost/dillowner%d:latest", time.Now().UnixNano())
	// Built first, so that it is removed after the stack's containers.
	buildImage(t, integrationEnv(t).engine, image, `FROM docker.io/library/busybox:1.36
USER nobody
CMD ["sh", "-c", "trap 'exit 0' TERM; while true; do sleep 1; done"]
`)
	f := newApplyFixture(t)
	bindRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	request := func(owner string) host.Request {
		f.recipe(map[string]string{"web": `image = "` + image + `"; pullPolicy = "never"
  mounts { new BindMount { source = "./data"; target = "/data"; ` + owner + ` } }`})
		r := f.request()
		r.Recipe.BindRoot, r.Recipe.ShipBinds = bindRoot, true
		return r
	}
	warned := func(p host.Plan) bool {
		for _, c := range p.Checks {
			if c.ID == host.CheckBindSource && strings.Contains(c.Detail, "cannot write") {
				return true
			}
		}
		return false
	}
	if p := f.plan(request("")); !warned(p) {
		t.Fatalf("no warning: %+v", p.Checks)
	}
	// Only the test's own user can be named: it need not be root.
	uid, gid := os.Getuid(), os.Getgid()
	r := request(fmt.Sprintf("owner { uid = %d; gid = %d }", uid, gid))
	reviewed := f.plan(r)
	res, err := f.h.Apply(f.ctx, host.ApplyRequest{RequestID: f.id(), Request: r, Digest: reviewed.Digest}, nil)
	if err != nil || res.Outcome != host.OutcomeSucceeded {
		t.Fatal(err, failureDetail(err), res)
	}
	info, err := os.Stat(filepath.Join(bindRoot, "data"))
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); int(st.Uid) != uid || int(st.Gid) != gid {
		t.Fatalf("owned by %d:%d", st.Uid, st.Gid)
	}
}
