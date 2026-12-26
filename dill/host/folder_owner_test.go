//go:build linux || darwin

package host_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/umayr/brine/dill/host"
)

func ownedRecipe(web, mount string) string {
	return fmt.Sprintf(`amends "../dill.pkl"
config { engine = "docker"; services {
  ["web"] { image = "busybox"; %s
    mounts { new BindMount { source = "./data"; target = "/data"; %s } } }
} }
`, web, mount)
}

// A plan says, before anything is made, that the user a container runs as
// cannot write the folder Dill will create; naming the owner settles it.
func TestPlanWarnsOfAFolderTheUserCannotWrite(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		web, mount string
		warns      bool
	}{
		"named user":     {web: `user = "app"`, warns: true},
		"numeric user":   {web: `user = "999:999"`, warns: true},
		"root":           {web: `user = "0:0"`},
		"no user known":  {},
		"read only":      {web: `user = "999"`, mount: "readOnly = true"},
		"owned by it":    {web: `user = "999"`, mount: "owner { uid = 999; gid = 999 }"},
		"owned by other": {web: `user = "999"`, mount: "owner { uid = 1000; gid = 1000 }", warns: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newShipRig(t, map[string]string{"app/main.pkl": ownedRecipe(tc.web, tc.mount)})
			plan, err := r.h.Plan(context.Background(), r.request())
			if err != nil {
				t.Fatal(err)
			}
			var found []host.Check
			for _, c := range plan.Checks {
				if c.ID == host.CheckBindSource {
					found = append(found, c)
				}
			}
			if len(found) != 1 || found[0].Status != host.CheckUnknown || strings.Contains(found[0].Detail, "cannot write") != tc.warns {
				t.Fatalf("%+v", found)
			}
		})
	}
}

// An update leaves a delivered file to whom it was given on the host.
func TestShipBindsFileOwner(t *testing.T) {
	t.Parallel()
	r := newShipRig(t, map[string]string{"app/conf/app.conf": "v1"})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	// Root gives it to anyone; another user, to a group of theirs.
	uid, gid := os.Getuid(), -1
	if uid == 0 {
		uid, gid = 12345, 12345
	} else if groups, err := os.Getgroups(); err == nil {
		gid = groups[len(groups)-1]
	}
	path := filepath.Join(r.bindRoot, "app", "conf", "app.conf")
	if err := os.Chown(path, uid, gid); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	r.write(r.root, "app/conf/app.conf", "v2")
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	was, is := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if r.read("conf/app.conf") != "v2" || is.Uid != was.Uid || is.Gid != was.Gid {
		t.Errorf("%q belongs to %d:%d, was %d:%d", r.read("conf/app.conf"), is.Uid, is.Gid, was.Uid, was.Gid)
	}
}

// The owner is given to a folder Dill creates, never to one that is there.
func TestShipBindsFolderOwner(t *testing.T) {
	t.Parallel()
	uid, gid := os.Getuid(), os.Getgid()
	owner := fmt.Sprintf("owner { uid = %d; gid = %d }", uid, gid)
	owned := func(t *testing.T, r *shipRig) (int, int) {
		t.Helper()
		info, err := os.Stat(filepath.Join(r.bindRoot, "app", "data"))
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		return int(st.Uid), int(st.Gid)
	}
	r := newShipRig(t, map[string]string{"app/main.pkl": ownedRecipe("", owner)})
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	if u, g := owned(t, r); u != uid || g != gid {
		t.Fatalf("owned by %d:%d", u, g)
	}
	if uid == 0 {
		t.Skip("root can give a folder to anyone")
	}
	// An owner that cannot be set leaves no folder behind.
	r = newShipRig(t, map[string]string{"app/main.pkl": ownedRecipe("", "owner { uid = 12345; gid = 12345 }")})
	if _, _, err := r.ship(true); err == nil {
		t.Fatal("gave a folder away without the right to")
	}
	if _, err := os.Lstat(filepath.Join(r.bindRoot, "app", "data")); !os.IsNotExist(err) {
		t.Fatalf("the folder was left: %v", err)
	}
	// One that is there is left as it is.
	if err := os.MkdirAll(filepath.Join(r.bindRoot, "app", "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.ship(true); err != nil {
		t.Fatal(err)
	}
	if u, _ := owned(t, r); u != uid {
		t.Fatalf("changed the owner to %d", u)
	}
}
