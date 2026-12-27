package config

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requirePkl(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
}

func TestMountKinds(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	svc, err := pklService(t, `
    mounts {
      ["/a"] { volume = "data"; readOnly = true }
      ["/b"] { bind = "/srv/b"; readOnly = true; propagation = "rslave"; relabel = "shared"; expect { id = "disk" } }
      ["/c"] { bind = "./c"; owner { uid = 1; gid = 2 } }
      ["/d"] { tmpfs = true; size = 64.mib; mode = 0o700; noexec = false; nosuid = false; nodev = false }
      ["/e"] { tmpfs = true }
      ["/f"] { volume = "data"; tmpfs = false }
    }
} }
volumes { ["data"] {} }
local ignored = new Dynamic { ["x"] {`)
	if err != nil {
		t.Fatal(err)
	}
	mounts, err := svc.NormalizedVolumes()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range mounts {
		got = append(got, m.Type+" "+m.Target)
	}
	if want := "volume /a,bind /b,bind /c,tmpfs /d,tmpfs /e,volume /f"; strings.Join(got, ",") != want {
		t.Fatalf("mounts %v, want %s", got, want)
	}
	a, b, c, d, e := mounts[0], mounts[1], mounts[2], mounts[3], mounts[4]
	if a.Source != "data" || !a.ReadOnly {
		t.Errorf("volume: %+v", a)
	}
	if !b.ReadOnly || b.Propagation != "rslave" || b.Relabel != "shared" || b.Expect == nil || b.Expect.ID != "disk" {
		t.Errorf("bind: %+v", b)
	}
	if c.ReadOnly || c.Owner == nil || c.Owner.UID != 1 || c.Owner.GID != 2 {
		t.Errorf("bind with an owner: %+v", c)
	}
	if o := d.Tmpfs; o.Size != 64<<20 || o.Mode == nil || *o.Mode != 0o700 || o.NoExec || o.NoSuid || o.NoDev {
		t.Errorf("tmpfs: %+v", o)
	}
	if !e.Tmpfs.IsDefault() {
		t.Errorf("default tmpfs: %+v", e.Tmpfs)
	}
}

func TestMountsThatAreRefused(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	const none, two = "A mount needs one of volume, bind and tmpfs = true.", "A mount takes only one of volume, bind and tmpfs = true."
	cases := map[string]string{
		``:                                        none,
		`readOnly = true`:                         none,
		`tmpfs = false`:                           none,
		`volume = "v"; bind = "/a"`:               two,
		`volume = "v"; tmpfs = true`:              two,
		`bind = "/a"; tmpfs = true`:               two,
		`tmpfs = true; readOnly = true`:           "readOnly is for a volume or a bind mount.",
		`tmpfs = true; readOnly = false`:          "readOnly is for a volume or a bind mount.",
		`bind = "data"`:                           "bind",
		`bind = "./a"; expect { id = "x" }`:       "expect",
		`bind = "/a"; owner { uid = 1; gid = 1 }`: "owner",
	}
	// What only one kind takes, on the others; also where it says the default.
	forBind := []string{`propagation = "rslave"`, `relabel = "shared"`, `expect { id = "x" }`, `owner { uid = 1; gid = 1 }`}
	forTmpfs := []string{`size = 1.mib`, `mode = 0`, `noexec = true`, `noexec = false`, `nosuid = true`, `nosuid = false`, `nodev = true`, `nodev = false`}
	wrong := func(kind, message string, settings []string) {
		for _, setting := range settings {
			name := setting[:strings.IndexAny(setting, " {")]
			cases[kind+"; "+setting] = name + " is for a " + message + "."
		}
	}
	wrong(`volume = "v"`, "bind mount", forBind)
	wrong(`tmpfs = true`, "bind mount", forBind)
	wrong(`volume = "v"`, "tmpfs mount", forTmpfs)
	wrong(`bind = "/a"`, "tmpfs mount", forTmpfs)
	for mount, want := range cases {
		_, err := pklService(t, `mounts { ["/x"] { `+mount+` } }`)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v, want %q", mount, err, want)
		}
	}
}

func TestAmendingTurnsAVolumeIntoABind(t *testing.T) {
	t.Parallel()
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ change, want, refused string }{
		"bind":      {change: `volume = null; bind = "/srv/data"`, want: "bind /srv/data"},
		"tmpfs":     {change: `volume = null; tmpfs = true`, want: "tmpfs "},
		"unchanged": {change: `readOnly = true`, want: "volume data"},
		"both":      {change: `bind = "/srv/data"`, refused: "A mount takes only one of volume, bind and tmpfs = true."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := confinedIn(t, map[string]string{
				"base.pkl": "amends \"file://" + schema + "\"\nname = \"app\"; engine = \"docker\"; volumes { [\"data\"] {} }\n" +
					"services { [\"web\"] { image = \"nginx\"; mounts { [\"/data\"] { volume = \"data\" } } } }\n",
				"compose.pkl": "amends \"base.pkl\"\nservices { [\"web\"] { mounts { [\"/data\"] { " + tc.change + " } } } }\n",
			})
			c.Root, c.BindBase = filepath.Clean(c.Root), "/srv/stack"
			cfg, err := Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("err = %v, want %q", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			mounts, err := cfg.Services["web"].NormalizedVolumes()
			if err != nil || len(mounts) != 1 || mounts[0].Type+" "+mounts[0].Source != tc.want {
				t.Fatalf("%+v %v, want %q", mounts, err, tc.want)
			}
		})
	}
}

func TestLoggingSettingsGoWithTheDriver(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	for _, driver := range []string{"json-file", "local", "journald", "none"} {
		svc, err := pklService(t, `logging { driver = "`+driver+`" }`)
		if err != nil || svc.Logging == nil || svc.Logging.Driver != driver {
			t.Errorf("%s: %v", driver, err)
		}
	}
	cases := map[string]string{
		`driver = "json-file"; maxFile = 2`:     "maxFile needs maxSize.",
		`driver = "local"; compress = false`:    "compress needs maxSize.",
		`driver = "json-file"; compress = true`: "compress needs maxSize.",
	}
	for _, driver := range []string{"journald", "none"} {
		for _, setting := range []string{"maxSize = 1.mib", "maxFile = 2", "compress = false"} {
			name, _, _ := strings.Cut(setting, " ")
			cases[`driver = "`+driver+`"; `+setting] = name + " is for json-file and local logs."
		}
	}
	for body, want := range cases {
		if _, err := pklService(t, `logging { `+body+` }`); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", body, err, want)
		}
	}
}

func TestUlimitsAsTwoLimitsOrOne(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	svc, err := pklService(t, `ulimits { ["nofile"] { soft = 1024; hard = 65536 }; ["nproc"] = 512 }`)
	if err != nil {
		t.Fatal(err)
	}
	if svc.Ulimits["nofile"] != (Ulimit{Soft: 1024, Hard: 65536}) || svc.Ulimits["nproc"] != (Ulimit{Soft: 512, Hard: 512}) {
		t.Fatalf("ulimits: %+v", svc.Ulimits)
	}
}

func TestCpusetAsText(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	for written, want := range map[string]string{"0": "0", "0,2,4-7": "0,2,4-7", "8-15,5,0-3": "0-3,5,8-15", "3-3": "3", "00-01,2": "0-2"} {
		svc, err := pklService(t, `cpuset = "`+written+`"`)
		if err != nil || string(svc.Cpuset) != want {
			t.Errorf("%q: %v %v, want %q", written, svc, err, want)
		}
	}
	for _, written := range []string{"", " 0", "0, 2", "0,", ",0", "0-", "-1", "1-2-3", "a", "0;1"} {
		if _, err := pklService(t, `cpuset = "`+written+`"`); err == nil || !strings.Contains(err.Error(), "cpuset: write CPU numbers and ranges") {
			t.Errorf("%q: %v", written, err)
		}
	}
	if _, err := pklService(t, `cpuset = "0,7-4"`); err == nil || !strings.Contains(err.Error(), "cpuset: the range 7-4 ends before it starts.") {
		t.Errorf("reversed: %v", err)
	}
}

func TestSnapshotAndMarkerNeedNoClassName(t *testing.T) {
	t.Parallel()
	requirePkl(t)
	svc, err := pklService(t, `
    snapshot { image = "postgres:17"; save { "sh"; "-c"; "save" }; keep { count = 3 } }
    mounts { ["/data"] { bind = "/srv/data"; expect { id = "disk" } } }`)
	if err != nil {
		t.Fatal(err)
	}
	if svc.Snapshot == nil || svc.Snapshot.Image != "postgres:17" || svc.Snapshot.Keep.Count != 3 {
		t.Fatalf("snapshot: %+v", svc.Snapshot)
	}
}
