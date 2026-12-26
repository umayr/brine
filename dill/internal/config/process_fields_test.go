package config

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestProcessFieldsActualPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	svc, err := pklService(t, `
    readOnlyRootFilesystem = true
    groupAdd { 65532; "video"; 0; "app$"; "_x.y-z" }
    platform = "linux/arm/v7"
    workingDir = "/srv/app"
    extraHosts {
      new { hostname = "db.example.com"; address = "10.0.0.5" }
      new { hostname = "db.example.com"; address = "::1" }
      new { hostname = "gw"; address = "host-gateway" }
    }
    logging = new JsonFileLogging { maxSize = 10.mib; maxFile = 3; compress = true }
    mounts {
      new TmpfsMount { target = "/run"; size = 64.mib; mode = 0o1777; noexec = false; nosuid = false; nodev = false }
      new TmpfsMount { target = "/tmp" }
    }`)
	if err != nil {
		t.Fatal(err)
	}
	if !svc.ReadOnlyRootFilesystem || !slices.Equal(svc.NormalizedGroups(), []string{"0", "65532", "_x.y-z", "app$", "video"}) ||
		svc.Platform != "linux/arm/v7" || svc.WorkingDir != "/srv/app" || len(svc.ExtraHosts) != 3 {
		t.Fatalf("decoded: %+v", svc)
	}
	if l := svc.Logging; l == nil || l.Driver != "json-file" || *l.MaxSize != 10<<20 || *l.MaxFile != 3 || !*l.Compress {
		t.Fatalf("logging: %+v", svc.Logging)
	}
	vols, err := svc.NormalizedVolumes()
	if err != nil {
		t.Fatal(err)
	}
	run, tmp := vols[0].Tmpfs, vols[1].Tmpfs
	if run.Size != 64<<20 || run.Mode == nil || *run.Mode != 0o1777 || run.NoExec || run.NoSuid || run.NoDev {
		t.Fatalf("run tmpfs: %+v", run)
	}
	if !tmp.IsDefault() {
		t.Fatalf("default tmpfs: %+v", tmp)
	}
	for _, driver := range []string{"new LocalLogging { maxSize = 1.gb; maxFile = 1000 }", "new JournaldLogging {}", "new NoLogging {}", "new JsonFileLogging {}", "new LocalLogging { maxSize = 1.b; compress = false }"} {
		if _, err := pklService(t, "logging = "+driver); err != nil {
			t.Errorf("%s: %v", driver, err)
		}
	}
	for _, body := range []string{`platform = "linux/amd64"`, `platform = "linux/riscv64"`, `workingDir = "/"`, `groupAdd { 4294967295 }`, `readOnlyRootFilesystem = false`,
		`extraHosts { new { hostname = "a"; address = "192.168.1.1" } }`,
		`extraHosts { new { hostname = "a-1.b-2.example"; address = "2001:db8::1" } }`,
		`mounts { new TmpfsMount { target = "/x"; mode = 0 } }`, `mounts { new TmpfsMount { target = "/x"; mode = 0o7777; size = 1.b } }`} {
		if _, err := pklService(t, body); err != nil {
			t.Errorf("accepted value rejected: %s: %v", body, err)
		}
	}
}

func TestProcessFieldsRejectedByPkl(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	long := strings.Repeat("a", 64)
	for name, body := range map[string]string{
		"readOnly string":       `readOnlyRootFilesystem = "true"`,
		"group duplicate":       `groupAdd { 5; 5 }`,
		"group name duplicate":  `groupAdd { "video"; "video" }`,
		"group negative":        `groupAdd { -1 }`,
		"group too large":       `groupAdd { 4294967296 }`,
		"group float":           `groupAdd { 1.5 }`,
		"group digit name":      `groupAdd { "1abc" }`,
		"group numeric string":  `groupAdd { "123" }`,
		"group empty":           `groupAdd { "" }`,
		"group space":           `groupAdd { "a b" }`,
		"group too long":        `groupAdd { "` + strings.Repeat("g", 33) + `" }`,
		"group dollar middle":   `groupAdd { "a$b" }`,
		"group string form":     `groupAdd = "video"`,
		"platform unknown":      `platform = "linux/mips"`,
		"platform windows":      `platform = "windows/amd64"`,
		"platform short":        `platform = "amd64"`,
		"platform variant":      `platform = "linux/arm64/v8"`,
		"workingDir relative":   `workingDir = "app"`,
		"workingDir dotdot":     `workingDir = "/a/../b"`,
		"workingDir slash":      `workingDir = "/a/"`,
		"workingDir double":     `workingDir = "/a//b"`,
		"host name dash":        `extraHosts { new { hostname = "-x"; address = "10.0.0.1" } }`,
		"host name underscore":  `extraHosts { new { hostname = "a_b"; address = "10.0.0.1" } }`,
		"host name empty":       `extraHosts { new { hostname = ""; address = "10.0.0.1" } }`,
		"host label long":       `extraHosts { new { hostname = "` + long + `.example"; address = "10.0.0.1" } }`,
		"host name trailing":    `extraHosts { new { hostname = "a."; address = "10.0.0.1" } }`,
		"host address bad":      `extraHosts { new { hostname = "a"; address = "1.2.3" } }`,
		"host address name":     `extraHosts { new { hostname = "a"; address = "localhost" } }`,
		"host address bracket":  `extraHosts { new { hostname = "a"; address = "[::1]" } }`,
		"host old string":       `extraHosts { "a:10.0.0.1" }`,
		"host duplicate":        `extraHosts { new { hostname = "a"; address = "::1" } new { hostname = "a"; address = "::1" } }`,
		"logging maxFile only":  `logging = new JsonFileLogging { maxFile = 3 }`,
		"logging compress only": `logging = new LocalLogging { compress = true }`,
		"logging maxFile zero":  `logging = new JsonFileLogging { maxSize = 1.mib; maxFile = 0 }`,
		"logging maxFile big":   `logging = new JsonFileLogging { maxSize = 1.mib; maxFile = 1001 }`,
		"logging size zero":     `logging = new JsonFileLogging { maxSize = 0.b }`,
		"logging size string":   `logging = new JsonFileLogging { maxSize = "10m" }`,
		"logging driver set":    `logging = new JsonFileLogging { driver = "local" }`,
		"logging journald opt":  `logging = new JournaldLogging { maxSize = 1.mib }`,
		"logging none opt":      `logging = new NoLogging { compress = true }`,
		"logging old mapping":   `logging = new Dynamic { driver = "json-file" }`,
		"tmpfs size zero":       `mounts { new TmpfsMount { target = "/x"; size = 0.b } }`,
		"tmpfs size string":     `mounts { new TmpfsMount { target = "/x"; size = "64m" } }`,
		"tmpfs mode negative":   `mounts { new TmpfsMount { target = "/x"; mode = -1 } }`,
		"tmpfs mode big":        `mounts { new TmpfsMount { target = "/x"; mode = 0o10000 } }`,
		"tmpfs noexec string":   `mounts { new TmpfsMount { target = "/x"; noexec = "yes" } }`,
		"bind tmpfs size":       `mounts { new BindMount { source = "/h"; target = "/x"; size = 1.mib } }`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := pklService(t, body); err == nil {
				t.Fatal("accepted")
			}
		})
	}
}

func TestGroupIDJSON(t *testing.T) {
	t.Parallel()
	var g []GroupID
	if err := json.Unmarshal([]byte(`[65532,"video",0,"app$"]`), &g); err != nil || !slices.Equal(g, []GroupID{"65532", "video", "0", "app$"}) {
		t.Fatalf("%v %v", g, err)
	}
	if out, _ := json.Marshal(g); string(out) != `[65532,"video",0,"app$"]` {
		t.Fatalf("marshal: %s", out)
	}
	for _, in := range []string{`[-1]`, `[4294967296]`, `[1.5]`, `[1e3]`, `[true]`, `[null]`, `[""]`, `["1abc"]`, `["123"]`, `["a b"]`, `[{}]`} {
		var bad []GroupID
		if err := json.Unmarshal([]byte(in), &bad); err == nil {
			t.Errorf("%s accepted as %v", in, bad)
		}
	}
}

func TestValidateProcessFields(t *testing.T) {
	t.Parallel()
	size, zero, big, one := int64(1<<20), int64(0), 1001, 1
	yes := true
	for name, tc := range map[string]struct {
		svc  Service
		want string
	}{
		"group duplicate":     {Service{GroupAdd: []GroupID{"5", "5"}}, "groupAdd"},
		"group invalid":       {Service{GroupAdd: []GroupID{"a b"}}, "groupAdd"},
		"group range":         {Service{GroupAdd: []GroupID{"4294967296"}}, "groupAdd"},
		"platform":            {Service{Platform: "linux/mips"}, "platform"},
		"workingDir":          {Service{WorkingDir: "app"}, "workingDir"},
		"host name":           {Service{ExtraHosts: []ExtraHost{{"-bad", "10.0.0.1"}}}, "extraHosts[0]"},
		"host address":        {Service{ExtraHosts: []ExtraHost{{"a", "nope"}}}, "address"},
		"host duplicate":      {Service{ExtraHosts: []ExtraHost{{"a", "::1"}, {"A", "0:0:0:0:0:0:0:1"}}}, "duplicate"},
		"logging driver":      {Service{Logging: &Logging{Driver: "syslog"}}, "logging driver"},
		"journald options":    {Service{Logging: &Logging{Driver: "journald", MaxSize: &size}}, "does not take"},
		"none options":        {Service{Logging: &Logging{Driver: "none", Compress: &yes}}, "does not take"},
		"maxSize zero":        {Service{Logging: &Logging{Driver: "json-file", MaxSize: &zero}}, "positive"},
		"maxFile range":       {Service{Logging: &Logging{Driver: "local", MaxSize: &size, MaxFile: &big}}, "maxFile"},
		"maxFile needs size":  {Service{Logging: &Logging{Driver: "local", MaxFile: &one}}, "require maxSize"},
		"compress needs size": {Service{Logging: &Logging{Driver: "json-file", Compress: &yes}}, "require maxSize"},
	} {
		t.Run(name, func(t *testing.T) {
			err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &tc.svc}})
			if err == nil || !strings.Contains(err.Error(), `service "web"`) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
	ok := Service{GroupAdd: []GroupID{"5", "video"}, Platform: "linux/arm64", WorkingDir: "/", ReadOnlyRootFilesystem: true,
		ExtraHosts: []ExtraHost{{"a", "::1"}, {"a", "10.0.0.1"}, {"gw", HostGateway}},
		Logging:    &Logging{Driver: "json-file", MaxSize: &size, MaxFile: &one, Compress: &yes}}
	if err := ValidateRuntime(&DillConfig{Services: map[string]*Service{"web": &ok}}); err != nil {
		t.Fatal(err)
	}
}

func TestTmpfsMountNormalization(t *testing.T) {
	t.Parallel()
	mounts := func(raw string) ([]VolumeMount, error) {
		return NormalizeVolumes([]json.RawMessage{json.RawMessage(raw)}, "")
	}
	got, err := mounts(`{"type":"tmpfs","target":"/run","size":67108864,"mode":1023,"noexec":false,"nosuid":true,"nodev":false}`)
	if err != nil {
		t.Fatal(err)
	}
	o := got[0].Tmpfs
	if o.Size != 64<<20 || *o.Mode != 0o1777 || o.NoExec || !o.NoSuid || o.NoDev {
		t.Fatalf("%+v", o)
	}
	if strings.Join(o.EngineOptions(), ",") != "exec,nosuid,dev,size=67108864,mode=1777" {
		t.Fatalf("engine options: %v", o.EngineOptions())
	}
	d, _ := mounts(`{"type":"tmpfs","target":"/run"}`)
	if !d[0].Tmpfs.IsDefault() || strings.Join(d[0].Tmpfs.EngineOptions(), ",") != "noexec,nosuid,nodev" {
		t.Fatalf("defaults: %+v", d[0].Tmpfs)
	}
	for name, raw := range map[string]string{
		"size zero":      `{"type":"tmpfs","target":"/x","size":0}`,
		"size negative":  `{"type":"tmpfs","target":"/x","size":-1}`,
		"mode negative":  `{"type":"tmpfs","target":"/x","mode":-1}`,
		"mode too big":   `{"type":"tmpfs","target":"/x","mode":4096}`,
		"flag string":    `{"type":"tmpfs","target":"/x","noexec":"yes"}`,
		"bind size":      `{"type":"bind","source":"/h","target":"/x","size":1}`,
		"volume mode":    `{"type":"volume","volume":"v","target":"/x","mode":1}`,
		"bind flag":      `{"type":"bind","source":"/h","target":"/x","nodev":false}`,
		"unknown option": `{"type":"tmpfs","target":"/x","uid":1}`,
	} {
		if _, err := mounts(raw); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestParseTmpfsOptionsAndSize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]int64{"1": 1, "64k": 64 << 10, "64K": 64 << 10, "64m": 64 << 20, "2g": 2 << 30, "65536": 65536} {
		if got, ok := ParseTmpfsSize(in); !ok || got != want {
			t.Errorf("%q: %d %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "0", "-1", "1.5m", "m", "64mb", "99999999999999999999", "9999999999g"} {
		if _, ok := ParseTmpfsSize(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
	o := ParseTmpfsOptions([]string{"rw", "exec", "nosuid", "size=1m", "mode=755", "tmpcopyup"}, true, false, true)
	if o.NoExec || !o.NoSuid || !o.NoDev || o.Size != 1<<20 || *o.Mode != 0o755 {
		t.Fatalf("%+v", o)
	}
	o = ParseTmpfsOptions(nil, true, true, true)
	if !o.IsDefault() {
		t.Fatalf("%+v", o)
	}
}

func TestExtraHostNormalization(t *testing.T) {
	t.Parallel()
	h := ExtraHost{Hostname: "DB.Example.COM", Address: "2001:0DB8:0:0:0:0:0:1"}
	if h.Entry() != "db.example.com:2001:db8::1" {
		t.Fatal(h.Entry())
	}
	if got, ok := ParseExtraHostEntry("DB.example.com:2001:db8::1"); !ok || got != h.Normalized() {
		t.Fatalf("%+v %v", got, ok)
	}
	if (ExtraHost{Hostname: "gw", Address: HostGateway}).Entry() != "gw:host-gateway" {
		t.Fatal("host-gateway")
	}
	for _, bad := range []string{"", "nohost", ":1.2.3.4", "host:"} {
		if _, ok := ParseExtraHostEntry(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func hashOf(t *testing.T, svc *Service) string {
	t.Helper()
	h, err := ServiceConfigHash("stk", "web", svc)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestProcessFieldsHash(t *testing.T) {
	t.Parallel()
	size, one := int64(1<<20), 1
	base := func() *Service {
		return &Service{Image: "app:1", BaseDir: "/b", Mounts: []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp"}`)}}
	}
	want := hashOf(t, base())

	// Unset fields, explicit defaults and default tmpfs flags leave the hash unchanged.
	explicit := base()
	explicit.Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp","noexec":true,"nosuid":true,"nodev":true}`)}
	explicit.GroupAdd, explicit.ExtraHosts = []GroupID{}, []ExtraHost{}
	if hashOf(t, explicit) != want {
		t.Fatal("defaults changed the hash")
	}
	payload, err := serviceHashPayload("stk", "web", explicit)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"ReadOnlyRootFilesystem", "GroupAdd", "Platform", "WorkingDir", "ExtraHosts", "Logging", "Tmpfs"} {
		if strings.Contains(string(payload), key) {
			t.Errorf("unset %s appears in the hash payload", key)
		}
	}
	noCompress := false
	for name, mutate := range map[string]func(*Service){
		"readOnly":   func(s *Service) { s.ReadOnlyRootFilesystem = true },
		"groups":     func(s *Service) { s.GroupAdd = []GroupID{"video"} },
		"platform":   func(s *Service) { s.Platform = "linux/arm64" },
		"workingDir": func(s *Service) { s.WorkingDir = "/app" },
		"hosts":      func(s *Service) { s.ExtraHosts = []ExtraHost{{"a", "10.0.0.1"}} },
		"logging":    func(s *Service) { s.Logging = &Logging{Driver: "none"} },
		"tmpfs size": func(s *Service) {
			s.Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp","size":1048576}`)}
		},
		"tmpfs exec": func(s *Service) {
			s.Mounts = []json.RawMessage{json.RawMessage(`{"type":"tmpfs","target":"/tmp","noexec":false}`)}
		},
	} {
		s := base()
		mutate(s)
		if hashOf(t, s) == want {
			t.Errorf("%s did not change the hash", name)
		}
	}
	// Canonical forms: group order, host spelling and compress=false do not matter.
	a, b := base(), base()
	a.GroupAdd, b.GroupAdd = []GroupID{"video", "5"}, []GroupID{"5", "video"}
	a.ExtraHosts, b.ExtraHosts = []ExtraHost{{"DB", "::1"}}, []ExtraHost{{"db", "0:0:0:0:0:0:0:1"}}
	a.Logging = &Logging{Driver: "json-file", MaxSize: &size, MaxFile: &one, Compress: &noCompress}
	b.Logging = &Logging{Driver: "json-file", MaxSize: &size, MaxFile: &one}
	if hashOf(t, a) != hashOf(t, b) {
		t.Fatal("equivalent spellings hash differently")
	}
	// Host order is meaningful.
	c, d := base(), base()
	c.ExtraHosts = []ExtraHost{{"a", "10.0.0.1"}, {"a", "10.0.0.2"}}
	d.ExtraHosts = []ExtraHost{{"a", "10.0.0.2"}, {"a", "10.0.0.1"}}
	if hashOf(t, c) == hashOf(t, d) {
		t.Fatal("host order ignored")
	}
}

func TestSplitPlatform(t *testing.T) {
	t.Parallel()
	for in, want := range map[string][3]string{"linux/amd64": {"linux", "amd64", ""}, "linux/arm/v7": {"linux", "arm", "v7"}} {
		o, a, v := SplitPlatform(in)
		if [3]string{o, a, v} != want {
			t.Errorf("%s: %v", in, [3]string{o, a, v})
		}
	}
	for _, p := range Platforms {
		if _, a, _ := SplitPlatform(p); a == "" {
			t.Errorf("%s", p)
		}
	}
}

func TestLoggingOptions(t *testing.T) {
	t.Parallel()
	size, files, off, on := int64(10<<20), 3, false, true
	got := Logging{Driver: "json-file", MaxSize: &size, MaxFile: &files, Compress: &on}.Options()
	if got["max-size"] != "10485760" || got["max-file"] != "3" || got["compress"] != "true" || len(got) != 3 {
		t.Fatalf("%v", got)
	}
	if o := (Logging{Driver: "local", MaxSize: &size, Compress: &off}).Options(); len(o) != 1 {
		t.Fatalf("compress=false must be omitted: %v", o)
	}
	if o := (Logging{Driver: "none"}).Options(); len(o) != 0 {
		t.Fatal(o)
	}
}
