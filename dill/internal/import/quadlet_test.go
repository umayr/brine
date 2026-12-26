package importer_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	importer "github.com/umayr/brine/dill/internal/import"
)

// evaluator checks recipes with the pinned Pkl, where it is installed.
func evaluator(t *testing.T) func(*testing.T, importer.Result) {
	t.Helper()
	schema, err := os.ReadFile("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	name := os.Getenv("PKL")
	if name == "" {
		name = "pkl"
	}
	pkl, lookup := exec.LookPath(name)
	if lookup != nil && os.Getenv("PKL") != "" {
		t.Fatal(lookup)
	}
	cache := t.TempDir()
	return func(t *testing.T, result importer.Result) {
		t.Helper()
		if lookup != nil {
			t.Skip("pinned pkl not installed; set PKL")
		}
		evaluate(t, pkl, cache, schema, result)
	}
}

// set is the files of text, each under a line "# name".
func set(text string) []importer.QuadletFile { return importer.SplitQuadlet(text) }

const image = "[Container]\nImage=example.org/app:1\n"

func TestQuadletRecipes(t *testing.T) {
	check := evaluator(t)
	for _, c := range []struct {
		name, files string
		options     importer.Options
		want, not   []string
		asks        bool // for paths, which the check is then given
	}{
		{name: "one file without a name takes the stack's", files: image, options: importer.Options{Name: "shop"},
			want: []string{`["shop"] {`, `image = "example.org/app:1"`}, not: []string{"containerName"}},
		{name: "exec, entrypoint and specifiers",
			files: "# a.container\n" + image + "ContainerName=my-%N\nEntrypoint=[\"/bin/sh\",\"-c\"]\nExec=\"echo 100%% $$HOME %n\" two\\x20words\n",
			want:  []string{`containerName = "my-a"`, `entrypoint { "/bin/sh"; "-c" }`, `command { "echo 100% $HOME a.service"; "two words" }`}},
		{name: "systemd fills in from [Service]",
			files: "# a.container\n" + image + "Exec=run ${PORT} $MODE\n[Service]\nEnvironment=PORT=80\n",
			want:  []string{`command { "run"; "80"; dill.required("MODE") }`, "systemd fills in $MODE"}},
		{name: "a $ inside a word stays", files: "# a.container\n" + image + "Environment=PW=pa$word\n",
			want: []string{`["PW"] = "pa$word"`}, not: []string{"dill:helpers"}},
		{name: "home of a file under .config",
			files: "# /home/sam/.config/containers/systemd/a.container\n" + image + "Volume=%h/data:/data\nEnvironment=AT=%h\n",
			want:  []string{`source = "/home/sam/data"`, `["AT"] = "/home/sam"`}},
		{name: "home of a file of the machine",
			files: "# /etc/containers/systemd/a.container\n" + image + "Volume=%t/x.sock:/x.sock\nEnvironment=AT=%h WHO=%u\n",
			want:  []string{`source = "/run/x.sock"`, `["AT"] = "/root"`, `["WHO"] = "root"`}},
		{name: "home that is not known is asked for", asks: true,
			files: "# a.container\n" + image + "Volume=%h/data:/data\nVolume=%t/bus:/bus\n",
			want:  []string{`"HOME_FOLDER"`, `"RUNTIME_FOLDER"`, "set the variable HOME_FOLDER"}},
		{name: "volumes of a new stack",
			files: "# a.container\n" + image + "Volume=d.volume:/d:ro\nVolume=plain:/p\n# d.volume\n[Volume]\nVolumeName=kept\nLabel=a=b\n",
			want:  []string{`["d"] {`, `engineName = "kept"`, `["a"] = "b"`, `["plain"] {`, `ownership = "external"`, "podman volume create plain"}},
		{name: "volumes and names of a running stack are kept",
			files:   "# a.container\n" + image + "Volume=d.volume:/d\nVolume=./conf:/conf\nNetwork=n.network\n# d.volume\n[Volume]\n# n.network\n[Network]\nSubnet=10.1.0.0/24\n",
			options: importer.Options{PinVolumes: true, ProjectDir: "/srv/q"},
			want: []string{`engineName = "systemd-d"`, `containerName = "systemd-a"`, `source = "/srv/q/conf"`,
				`["n"] { ownership = "external"; engineName = "systemd-n" }`},
			not: []string{"subnet", "Compose"}},
		{name: "a new network keeps its settings",
			files: "# a.container\n" + image + "Network=n.network:ip=10.1.0.5,alias=api\n# n.network\n[Network]\nSubnet=10.1.0.0/24\nGateway=10.1.0.1\nInternal=true\n",
			want:  []string{`internal = true`, `subnet = "10.1.0.0/24"`, `ipv4Address = "10.1.0.5"`, `aliases { "api" }`}},
		{name: "networks of the machine and of others",
			files: "# a.container\n" + image + "Network=host\n# b.container\n" + image + "Network=shared\nNetworkAlias=bee\n# c.container\n" + image + "Network=pasta\n",
			want:  []string{`network = "host"`, `["shared"] { ownership = "external" }`, `aliases { "bee" }`}},
		{name: "mounts",
			files: "# a.container\n" + image + "Mount=type=tmpfs,destination=/t,tmpfs-size=1m\nMount=type=volume,src=v.volume,dst=/v,ro\n# v.volume\n[Volume]\n",
			want:  []string{`["/t"] = new TmpfsMount {`, `["/v"] { volume = "v"; readOnly = true }`}},
		{name: "an image file is read", files: "# a.container\n[Container]\nImage=i.image\n# i.image\n[Image]\nImage=example.org/i:2\nTLSVerify=false\n",
			want: []string{`image = "example.org/i:2"`, "i.image: TLSVerify on line 3 is left out"}},
		{name: "a job that runs first",
			files: "# a.container\n[Unit]\nRequires=m.service\nAfter=m.service\n" + image + "# m.container\n" + image + "Exec=migrate\n[Service]\nType=oneshot\n",
			want:  []string{`["m"] { condition = "completed" }`}},
		{name: "a mounted secret is the stack's, which takes a name",
			files: "# a.container\n" + image + "User=999\nSecret=db_pass\n",
			want: []string{`name = "a"`, `secrets { "db-pass" }`, `["db-pass"] { target = "/run/secrets/db_pass"; uid = 999 }`,
				"Podman's db_pass"}},
		{name: "secrets whose names become one stay apart",
			files:   "# a.container\n" + image + "Secret=db_pass\nSecret=db.pass,uid=5,gid=6,mode=0440\nSecret=db_pass,target=again\n# b.container\n" + image + "Secret=db_pass\n",
			options: importer.Options{Name: "shop"},
			want: []string{`secrets { "db-pass"; "db-pass-2" }`, `["db-pass-2"] {`, `mode = 0o440`,
				"a.container: Secret db_pass on line 5 is left out"},
			not: []string{"/run/secrets/again"}},
		{name: "what has no counterpart is named",
			files: "# a.container\n[Unit]\nAfter=other.service\nConditionPathExists=/x\n" + image + "Annotation=a=b\nTimezone=local\n[Service]\nRestartSec=5\nExecStartPre=/bin/true\n" +
				"# k.kube\n[Kube]\nYaml=k.yml\n# b.build\n[Build]\n# t.timer\n[Timer]\nOnCalendar=daily\n# a.container.d/10-x.conf\n[Container]\nExec=x\n",
			want: []string{"depends on other.service", "nothing for: ConditionPathExists", "Annotation on line", "Timezone on line",
				"for systemd: RestartSec", "ExecStartPre on line", "k.kube is left out", "b.build is left out", "t.timer is left out", "drop-in folders are not read"},
			not: []string{`command = List("x")`}},
		{name: "what a timer starts is not a service",
			files: "# a.container\n" + image + "# job.container\n" + image + "[Service]\nType=oneshot\n# job.timer\n[Timer]\nOnCalendar=daily\n",
			want:  []string{"job.container is left out: job.timer starts it"}, not: []string{`["job"]`}},
		{name: "continued lines", files: "# a.container\n[Container]\nImage=example.org/app:1\nExec=one \\\n# said\n  two\n",
			want: []string{`command { "one"; "two" }`}},
		{name: "a health check that is off", files: "# a.container\n" + image + "HealthCmd=none\n", want: []string{"healthcheck = false"}},
		{name: "what head prints", files: "==> a.container <==\n" + image + "\n==> b.container <==\n" + image,
			want: []string{`["a"] {`, `["b"] {`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			result, err := importer.ConvertQuadlet(set(c.files), "dill.pkl", c.options)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range c.want {
				// A note is one line of the recipe.
				if !strings.Contains(string(result.Pkl), want) {
					t.Errorf("no %q in\n%s", want, result.Pkl)
				}
			}
			for _, not := range c.not {
				if strings.Contains(string(result.Pkl), not) {
					t.Errorf("%q in\n%s", not, result.Pkl)
				}
			}
			if c.asks {
				result.Values = map[string]string{"HOME_FOLDER": "/home/sam", "RUNTIME_FOLDER": "/run/user/1000"}
			}
			check(t, result)
		})
	}
}

func TestQuadletProblems(t *testing.T) {
	for _, c := range []struct {
		name, files string
		options     importer.Options
		want        []string // "file line key"
	}{
		{"no container", "# v.volume\n[Volume]\n", importer.Options{}, []string{" 0 "}},
		{"no image", "# a.container\n[Container]\nExec=x\n", importer.Options{}, []string{"a.container 0 Image"}},
		{"a build", "# a.container\n[Container]\nImage=b.build\n# b.build\n[Build]\n", importer.Options{}, []string{"a.container 2 Image"}},
		{"what would change what runs", "# a.container\n" + image + "PodmanArgs=--x\nUserNS=keep-id\nSeccompProfile=unconfined\nVolume=/data\nNope=1\nNetwork=container:x\n", importer.Options{},
			[]string{"a.container 3 PodmanArgs", "a.container 4 UserNS", "a.container 5 SeccompProfile", "a.container 6 Volume", "a.container 7 Nope", "a.container 8 Network"}},
		{"a value Compose's rules refuse", "# a.container\n" + image + "Memory=lots\n", importer.Options{}, []string{"a.container 3 Memory"}},
		{"a port", "# a.container\n" + image + "PublishPort=1:2:3:4\n", importer.Options{}, []string{"a.container 3 PublishPort"}},
		{"a file that is not there", "# a.container\n" + image + "Network=n.network\nVolume=v.volume:/v\nPod=p.pod\n", importer.Options{},
			[]string{"a.container 3 Network", "a.container 4 Volume", "a.container 5 Pod"}},
		{"a specifier that is not known", "# a.container\n" + image + "Environment=H=%H\n", importer.Options{}, []string{"a.container 3 Environment"}},
		{"a variable where none is read", "# a.container\n" + image + "HostName=${X}\n", importer.Options{}, []string{"a.container 3 HostName"}},
		{"a circle", "# a.container\n[Unit]\nAfter=b.container\n" + image + "# b.container\n[Unit]\nAfter=a.container\n" + image, importer.Options{}, []string{" 0 "}},
		{"a member with its own ports", "# a.container\n" + image + "Pod=p.pod\nPublishPort=80:80\n# p.pod\n[Pod]\n", importer.Options{}, []string{"a.container 4 PublishPort"}},
		{"running without a name", image, importer.Options{PinVolumes: true}, []string{" 0 "}},
		{"running without the folder", "# a.container\n" + image + "Volume=./x:/x\n", importer.Options{PinVolumes: true}, []string{"a.container 3 Volume"}},
		{"not a unit file", "# a.container\n[Container]\nimage\n", importer.Options{}, []string{"a.container 2 "}},
		{"secrets in a stack whose name cannot have them", "# a.container\n" + image + "Secret=k\n", importer.Options{Name: "My.App"}, []string{" 0 "}},
		{"an env file that is not given", "# a.container\n" + image + "EnvironmentFile=%h/a.env\n", importer.Options{}, []string{"a.container 3 EnvironmentFile"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			result, err := importer.ConvertQuadlet(set(c.files), "dill.pkl", c.options)
			var problems importer.Problems
			if !errors.As(err, &problems) || result.Pkl != nil {
				t.Fatalf("%v\n%s", err, result.Pkl)
			}
			var got []string
			for _, p := range problems {
				got = append(got, fmt.Sprintf("%s %d %s", p.File, p.Line, p.Field))
			}
			if !slices.Equal(got, c.want) {
				t.Fatalf("problems %q, want %q: %v", got, c.want, err)
			}
		})
	}
}

// example reads a folder of testdata as dill-import does.
func example(t *testing.T, name, under string) []importer.QuadletFile {
	t.Helper()
	dir := filepath.Join("testdata", "quadlet", name)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []importer.QuadletFile
	for _, e := range entries {
		content, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, importer.QuadletFile{Name: filepath.Join(under, e.Name()), Text: string(content)})
	}
	return files
}

func TestQuadletExamples(t *testing.T) {
	check := evaluator(t)
	const folder = "/home/sam/.config/containers/systemd"
	for name, want := range map[string]struct {
		recipe []string
		units  []string
	}{
		"app-with-database": {
			[]string{`["db"] { condition = "healthy" }`, `containerName = "blog-web"`, `hostIp = "127.0.0.1"`, `dill.required("POSTGRES_PASSWORD")`,
				`["POSTGRES_DB"] = "blog posts"`, `restart = "always"`, `relabel = "private"`, "AutoUpdate", "network-online.target", "TimeoutStartSec", "ExecStartPre"},
			[]string{"db.service", "web.service"},
		},
		"pod": {
			[]string{`network { service = "player" }`, "Dill has no pods", `user = "1000:1000"`, `volume = "media"`, `target = 8989`},
			[]string{"media-pod.service", "player.service", "shows.service"},
		},
		"vpn": {
			[]string{`network { service = "gluetun" }`, `protocol = "udp"`, `dill.required("WIREGUARD_PRIVATE_KEY")`, `stopGracePeriod = 60.s`,
				`["API_HINT"] = "100%"`, `["WHERE"] = "indexer"`, `["PROXY"] = "${HTTP_PROXY}"`, `"/config/my profile"`, `condition = "healthy"`},
			[]string{"downloads.service", "gluetun.service", "indexer.service"},
		},
	} {
		for _, running := range []bool{false, true} {
			t.Run(name+map[bool]string{false: " new", true: " running"}[running], func(t *testing.T) {
				result, err := importer.ConvertQuadlet(example(t, name, folder), "dill.pkl",
					importer.Options{Name: name, Engine: "podman", PinVolumes: running})
				if err != nil {
					t.Fatal(err)
				}
				for _, w := range want.recipe {
					if !strings.Contains(string(result.Pkl), w) {
						t.Errorf("no %q in\n%s", w, result.Pkl)
					}
				}
				if strings.Contains(string(result.Pkl), "made-up") {
					t.Errorf("a value of an env file is in the recipe:\n%s", result.Pkl)
				}
				var units []string
				if running {
					units = want.units
				}
				if !reflect.DeepEqual(result.Quadlet.Units, units) {
					t.Errorf("units %q, want %q", result.Quadlet.Units, units)
				}
				if command, ok := importer.QuadletStop(result.Quadlet.Units, result.Quadlet.Files); ok != running {
					t.Errorf("command %q", command)
				}
				check(t, result)
			})
		}
	}
}

func TestQuadletStop(t *testing.T) {
	got, _ := importer.QuadletStop([]string{"a.service", "p-pod.service"}, []string{"/home/sam/.config/containers/systemd/a.container", "/home/sam/.config/containers/systemd/p.pod"})
	want := "systemctl --user stop a.service p-pod.service && mkdir -p ~/quadlet-old && mv /home/sam/.config/containers/systemd/a.container /home/sam/.config/containers/systemd/p.pod ~/quadlet-old/ && systemctl --user daemon-reload"
	if got != want {
		t.Errorf("%s", got)
	}
	got, _ = importer.QuadletStop([]string{"a.service"}, []string{"/etc/containers/systemd/a.container"})
	if want := "sudo systemctl stop a.service && sudo mkdir -p /root/quadlet-old && sudo mv /etc/containers/systemd/a.container /root/quadlet-old/ && sudo systemctl daemon-reload"; got != want {
		t.Errorf("%s", got)
	}
	for _, bad := range [][2]string{{"a.service;id", "/etc/a.container"}, {"a.service", "/etc/$(id)/a.container"}, {"a.service", "a.container"}, {"a.service", "/etc/../a.container"}, {"-H.service", "/etc/a.container"}} {
		if got, ok := importer.QuadletStop([]string{bad[0]}, []string{bad[1]}); ok {
			t.Errorf("%q", got)
		}
	}
}

func TestSplitQuadlet(t *testing.T) {
	for text, want := range map[string]bool{
		"[Container]\n": true, "# a.container\n\n[Unit]\n": true, "==> a.pod <==\n[Pod]\n": true, "; x\n[Network]\n": true,
		"services:\n  a:\n    image: x\n": false, "name: x\n": false, "# [Container]\nservices: {}\n": false, "": false, "[a, b]": false,
	} {
		if importer.IsQuadlet(text) != want {
			t.Errorf("IsQuadlet(%q) is not %t", text, want)
		}
	}
	files := set("# a.container\n[Container]\n# see db.container\nImage=x\n# db.container\n\n[Container]\n# a.env\nK=v\n")
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	if want := []string{"a.container", "db.container", "a.env"}; !slices.Equal(names, want) {
		t.Errorf("%q, want %q", names, want)
	}
	// A comment that names a file does not cut a unit in two.
	for _, unit := range []string{
		"[Container]\nImage=x\n# web.env\nEnvironmentFile=web.env\n", "[Container]\nImage=x\n\n# a.timer\nExec=a\n",
		"[Container]\nImage=x\n# web.env\n\n[Service]\nRestart=always\n",
	} {
		if files := importer.SplitQuadlet(unit); len(files) != 1 {
			t.Errorf("%q is %d files", unit, len(files))
		}
	}
	result, err := importer.ConvertQuadlet(set("# a.container\n[Container]\nImage=x\n# old.env\nKEY=v\n"), "dill.pkl", importer.Options{})
	if err != nil || !strings.Contains(strings.Join(result.Notes, "\n"), "old.env is left out") {
		t.Errorf("an env file nothing names: %q %v", result.Notes, err)
	}
}

func TestQuadletLimits(t *testing.T) {
	big := []importer.QuadletFile{{Name: "a.container", Text: image + strings.Repeat("#\n", importer.MaxInputBytes)}}
	many := make([]importer.QuadletFile, importer.MaxQuadletFiles+1)
	for _, files := range [][]importer.QuadletFile{big, many} {
		if _, err := importer.ConvertQuadlet(files, "dill.pkl", importer.Options{}); err == nil {
			t.Error("converted")
		}
	}
}

// Quadlet files from anywhere are converted or refused, never a crash.
func FuzzConvertQuadlet(f *testing.F) {
	for _, s := range []string{
		"[Container]\nImage=x\nExec=sh -c 'a \"b' $X ${Y} %h %%\n",
		"# a.container\n[Unit]\nAfter=b.service\n[Container]\nImage=x\nPod=p.pod\nVolume=v.volume:/v\nSecret=s,type=env\nSecret=1.K,mode=0440\nMount=type=bind,src=./a,dst=/a\n# p.pod\n[Pod]\nPublishPort=80\n# v.volume\n[Volume]\n",
		"# a.container\n[Container]\nImage=i.image\nNetwork=n.network:ip=1.2.3.4\nHealthCmd=[\"CMD\"]\nUlimit=a=\n# n.network\n[Network]\nSubnet=1.2.3.0/24\nGateway=\n# i.image\n[Image]\n",
		"==> a.timer <==\n[Timer]\n==> a.container <==\n[Container]\nImage=\\\n", "[", "[]\n=",
	} {
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, text string, running bool) {
		_, _ = importer.ConvertQuadlet(set(text), "package://example.invalid/dill@0.0.0#/dill.pkl",
			importer.Options{PinVolumes: running, ProjectDir: "/srv/q", EnvFiles: map[string]string{}})
	})
}
