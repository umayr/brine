package importer

import (
	"slices"
	"strings"
	"testing"
)

// Each port has a name to change it by: web for the web page, else what the
// number is used for, and no two the same.
func TestPortNames(t *testing.T) {
	for written, want := range map[string]string{
		`"80:80", "443:443"`:                  "web https",
		`"443:443"`:                           "https",
		`"5432:5432"`:                         "postgres",
		`"2283:2283"`:                         "web",
		`"22:22", "3000:3000"`:                "ssh web",
		`"8085:8085", "51413", "51413/udp"`:   "web torrent torrent-udp",
		`"53:53/udp", "53:53", "80:80"`:       "dns-udp dns web",
		`"8080:80", "8081:80", "8082:80/udp"`: "web web-2 web-udp",
		`"81:81", "82:82"`:                    "port-81 port-82",
		`"7000-7001"`:                         "port-7000 port-7001",
		`"1:${A}", "2:${B}"`:                  "port port-2",
	} {
		out, err := convertService(t, "    ports: ["+written+"]\n")
		if err != nil {
			t.Errorf("%s: %v", written, err)
			continue
		}
		var got []string
		_, ports, _ := strings.Cut(out, "ports {\n")
		for _, line := range strings.Split(ports, "\n") {
			if name, ok := strings.CutPrefix(line, `      ["`); ok {
				name, _, _ = strings.Cut(name, `"`)
				got = append(got, name)
			}
		}
		if !slices.Equal(got, strings.Fields(want)) {
			t.Errorf("%s: %q, want %q", written, got, want)
		}
	}
}

// A secret mounted as a file is in the stack and in its service, and says only
// what differs.
func TestMountedSecrets(t *testing.T) {
	out, err := convertChecked(t, strings.NewReader("services:\n  db: {image: db}\n  web: {image: web}\n"), "dill.pkl", Options{Name: "shop",
		grants: map[string][]grant{
			"db":  {{name: "db-password"}},
			"web": {{name: "db-password", target: "/run/secrets/db_password", uid: 999, gid: 999, mode: 0o440}, {name: "api-key", target: "/run/secrets/api-key"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	recipe := string(out.Pkl)
	for _, want := range []string{
		`secrets { "api-key"; "db-password" }`,
		`secrets { ["db-password"] {} }`,
		`["db-password"] { target = "/run/secrets/db_password"; uid = 999; gid = 999; mode = 0o440 }; ["api-key"] {}`,
	} {
		if !has(recipe, want) {
			t.Errorf("missing %s in:\n%s", want, recipe)
		}
	}
}

// What Compose says nothing about is written where Dill would do otherwise: no
// restart, and the times of a health check as the image or engine has them.
func TestDefaultsAreThoseOfCompose(t *testing.T) {
	for body, want := range map[string][]string{
		"":                             {`restart = "no"`},
		"    restart: \"no\"\n":        {`restart = "no"`},
		"    restart: always\n":        {`restart = "always"`},
		"    healthcheck: {test: x}\n": {`healthcheck { test = "x"; interval = null; timeout = null; retries = null; startPeriod = null }`},
		"    healthcheck: {test: [CMD, x], retries: 2, timeout: 3s}\n": {`healthcheck { test { "x" }; interval = null; timeout = 3.s; retries = 2; startPeriod = null }`},
		"    healthcheck: {disable: true}\n":                           {"healthcheck = false"},
	} {
		out, err := convertService(t, body)
		if err != nil {
			t.Errorf("%q: %v", body, err)
			continue
		}
		for _, w := range want {
			if !has(out, w) {
				t.Errorf("%q: missing %s in:\n%s", body, w, out)
			}
		}
	}
	out, err := convertService(t, "    restart: unless-stopped\n")
	if err != nil || strings.Contains(out, "restart") || strings.Contains(out, "healthcheck") || strings.Contains(out, "import") {
		t.Errorf("said what Dill does by itself: %v\n%s", err, out)
	}
}

// A variable dill:helpers cannot name is spelled in capitals, and said.
func TestVariablesAreSpelledAsTheRecipeCanReadThem(t *testing.T) {
	out, err := convertChecked(t, strings.NewReader("services:\n  a:\n    image: a:${tag}\n    environment: {B: \"${TAG}\", C: \"${_x:-1}\", D: \"${Tag:-2}\"}\n  b: {image: b, env_file: .env}\n"), "dill.pkl",
		Options{EnvFiles: map[string]string{".env": "tag=1.2\n"}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range out.Variables {
		got = append(got, v.Name)
	}
	if want := []string{"B_TAG", "TAG", "TAG_2", "TAG_3", "V__X"}; !slices.Equal(got, want) {
		t.Errorf("variables %q, want %q\n%s", got, want, out.Pkl)
	}
	if out.Values["TAG_3"] != "1.2" || !strings.Contains(string(out.Pkl), `"a:\(dill.required("TAG_3"))"`) {
		t.Errorf("values %q\n%s", out.Values, out.Pkl)
	}
	if note := "The variable tag of the Compose file is TAG_3 here."; !slices.Contains(out.Notes, note) {
		t.Errorf("no note %q: %q", note, out.Notes)
	}
}

// An empty value of .env is left unset where the recipe would otherwise take it
// for a value, and Compose does not.
func TestEmptyValuesOfDotEnv(t *testing.T) {
	out, err := convertChecked(t, strings.NewReader("services:\n  a:\n    image: a\n    environment: {B: \"${B:-d}\", C: \"${C}\", D: \"${D-d}\"}\n    ports: [\"${IP}:80:80\"]\n  b: {image: b, env_file: .env}\n"), "dill.pkl",
		Options{EnvFiles: map[string]string{".env": "B=\nC=\nD=\nIP=\n"}})
	if err != nil {
		t.Fatal(err)
	}
	_, b := out.Values["B"]
	_, c := out.Values["C"]
	_, d := out.Values["D"]
	_, ip := out.Values["IP"]
	if b || ip || !c || !d {
		t.Errorf("values %q\n%s", out.Values, out.Pkl)
	}
}

// pkl format breaks what is long, and the writer breaks it the same way.
func TestLongLinesAreAsPklFormatLeavesThem(t *testing.T) {
	long, path := strings.Repeat("LONG_NAME_", 6), "/srv/"+strings.Repeat("folder/", 16)+"end"
	text := strings.Repeat("text ", 25)
	compose := `services:
  a:
    image: ` + strings.Repeat("a", 120) + `
    command: [run, "` + text + `", "${` + long + `}", "${` + long + `:-` + text + `}"]
    environment:
      A: "${` + long + `:-${` + long + `B:-${` + long + `C:?}}}"
      B: "x-${` + long + `+` + text + `}-y"
      C: "${` + long + `:+` + text + `}"
      ` + long + `: "${` + long + `}"
      D: "${` + long + `:?}"
    ports:
      - "${H_` + long + `}:${` + long + `P:-8080}:80${` + long + `T}"
      - "${IP_` + long + `:-127.0.0.1}:${P_` + long + `}:${T_` + long + `}/udp"
      - "${Q_` + long + `:-80${R_` + long + `}}:81"
    volumes:
      - "${` + long + `DIR}/` + strings.Repeat("e", 90) + `:/data:ro,z"
      - "${X_` + long + `:-/srv/` + strings.Repeat("d", 90) + `}:/more"
      - ` + path + `:` + path + `:ro,rslave
      - data:` + path + `/v
    tmpfs: ["` + path + `/t:size=64m,mode=1777,exec"]
    healthcheck: {test: [CMD, sh, -c, "` + text + `"], interval: 1h}
    labels: {` + long + `: "` + text + `"}
    ulimits: {nofile: {soft: 1024, hard: 2048}}
    cap_add: [NET_ADMIN, NET_RAW, SYS_TIME, SYS_NICE, CHOWN, DAC_OVERRIDE, FOWNER, SETGID, SETUID]
    networks:
      back: {aliases: [` + long + `, ` + long + `b]}
volumes:
  data: {driver: local, driver_opts: {device: ` + path + `}, labels: {a: b}}
networks:
  back:
    name: ` + long + `
    ipam: {config: [{subnet: "fd00:1:2:3::/64", gateway: "fd00:1:2:3::fffe", ip_range: "fd00:1:2:3::/80"}]}
`
	for _, opts := range []Options{{}, {PinVolumes: true, Project: "p", ProjectDir: path}, {PinVolumes: true, Project: "p"}} {
		if _, err := convertChecked(t, strings.NewReader(compose), "dill.pkl", opts); err != nil {
			t.Fatal(err)
		}
	}
}
