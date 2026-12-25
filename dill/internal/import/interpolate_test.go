package importer

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func pinnedPkl(t *testing.T) string {
	t.Helper()
	pkl := os.Getenv("PKL")
	if pkl == "" {
		pkl = "pkl"
	}
	pkl, err := exec.LookPath(pkl)
	if err != nil {
		if os.Getenv("PKL") != "" {
			t.Fatal(err)
		}
		t.Skip("pinned pkl not installed; set PKL")
	}
	pin, err := os.ReadFile(filepath.Join("..", "loader", "pkl-toolchain.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tc struct{ Version string }
	if json.Unmarshal(pin, &tc) != nil || tc.Version == "" {
		t.Fatal("invalid toolchain pin")
	}
	v, err := exec.Command(pkl, "--version").Output()
	if err != nil || !strings.HasPrefix(string(v), "Pkl "+tc.Version+" ") {
		if os.Getenv("PKL") != "" {
			t.Fatalf("PKL must match pinned version %s", tc.Version)
		}
		t.Skipf("pkl is not pinned version %s", tc.Version)
	}
	return pkl
}

func convertFile(t *testing.T, input string) string {
	t.Helper()
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Convert(strings.NewReader(input), schema)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(file, out, 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

// evalWith runs pkl with exactly the given environment.
func evalWith(t *testing.T, pkl, file string, env ...string) ([]byte, error) {
	cmd := exec.CommandContext(context.Background(), pkl, "eval", file, "-f", "json")
	cmd.Env = append([]string{"HOME=" + t.TempDir()}, env...)
	return cmd.CombinedOutput()
}

const interpolationCompose = `services:
  db:
    image: "postgres:${TAG:-16}"
    command: ["sh", "-c", "pg_isready -U ${PG_USR} && psql -U ${PG_USR} -d ${PG_USR}"]
    user: "${UID_:-1000}"
    labels: {owner: "${OWNER-nobody}", extra: "${EXTRA:+yes}", plus: "${PLUS+set}"}
    healthcheck:
      test: [CMD-SHELL, 'wget http://localhost:$${PORT}/health']
    environment:
      PASS: ${PASS}
      NEEDED: "${NEEDED:?need NEEDED}"
      NEEDED2: "${NEEDED2?need two}"
      DEF: "${DEF:-fallback}"
      DEF2: "${DEF2-other}"
      NESTED: "${A:-${B:-deep}}"
      MIXED: "a-${A}-b-$A-$$X-$$$$-${PASS}"
      PLAIN: "no dollars \\ \" here"
      LONE: "grep -qE '^(200|401)$' $1 cost $ 5$"
`

type interpResult struct {
	Config struct {
		Services map[string]struct {
			Image       string
			Command     []string
			User        string
			Labels      map[string]string
			Environment map[string]string
			Healthcheck struct{ Test []string }
		}
	}
}

func decodeInterp(t *testing.T, out []byte) (s struct {
	Image       string
	Command     []string
	User        string
	Labels      map[string]string
	Environment map[string]string
	Healthcheck struct{ Test []string }
}) {
	t.Helper()
	var r interpResult
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatal(err)
	}
	return r.Config.Services["db"]
}

func TestInterpolationEvaluates(t *testing.T) {
	pkl := pinnedPkl(t)
	file := convertFile(t, interpolationCompose)
	base := []string{"PG_USR=admin", "PASS=s3cret", "NEEDED=n", "NEEDED2=n2", "A=aa"}
	out, err := evalWith(t, pkl, file, base...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s := decodeInterp(t, out)
	want := map[string]string{"PASS": "s3cret", "NEEDED": "n", "NEEDED2": "n2", "DEF": "fallback", "DEF2": "other", "NESTED": "aa", "MIXED": "a-aa-b-aa-$X-$$-s3cret", "PLAIN": `no dollars \ " here`, "LONE": `grep -qE '^(200|401)$' $1 cost $ 5$`}
	for k, v := range want {
		if s.Environment[k] != v {
			t.Errorf("%s = %q, want %q", k, s.Environment[k], v)
		}
	}
	if s.Image != "postgres:16" || s.User != "1000" {
		t.Errorf("image/user: %q %q", s.Image, s.User)
	}
	if s.Command[2] != "pg_isready -U admin && psql -U admin -d admin" {
		t.Errorf("command: %q", s.Command[2])
	}
	if s.Labels["owner"] != "nobody" || s.Labels["extra"] != "" || s.Labels["plus"] != "" {
		t.Errorf("labels: %v", s.Labels)
	}
	if s.Healthcheck.Test[1] != "wget http://localhost:${PORT}/health" {
		t.Errorf("healthcheck: %q", s.Healthcheck.Test)
	}
	// Overrides, empty values and the alternative forms.
	out, err = evalWith(t, pkl, file, append(base, "TAG=15", "UID_=", "OWNER=", "EXTRA=1", "PLUS=", "DEF=", "DEF2=", "B=bb")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s = decodeInterp(t, out)
	if s.Image != "postgres:15" || s.User != "1000" || s.Labels["owner"] != "" || s.Labels["extra"] != "yes" || s.Labels["plus"] != "set" || s.Environment["DEF"] != "fallback" || s.Environment["DEF2"] != "" {
		t.Errorf("overrides: %+v", s)
	}
}

func TestInterpolationFailsClosedNamingVariable(t *testing.T) {
	pkl := pinnedPkl(t)
	file := convertFile(t, interpolationCompose)
	base := []string{"PG_USR=admin", "PASS=topsecretvalue", "NEEDED=n", "NEEDED2=n2", "A=aa"}
	for _, tc := range []struct{ drop, want string }{
		{"PASS", "env:PASS"},
		{"PG_USR", "env:PG_USR"},
		{"NEEDED", "required variable NEEDED is missing a value: need NEEDED"},
		{"NEEDED2", "required variable NEEDED2 is missing a value: need two"},
		{"A", "env:A"},
	} {
		var env []string
		for _, e := range base {
			if !strings.HasPrefix(e, tc.drop+"=") {
				env = append(env, e)
			}
		}
		out, err := evalWith(t, pkl, file, env...)
		if err == nil || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "topsecretvalue") {
			t.Errorf("drop %s: err=%v output=%s", tc.drop, err, out)
		}
	}
	// ":?" also rejects an empty value.
	out, err := evalWith(t, pkl, file, "PG_USR=admin", "PASS=p", "NEEDED=", "NEEDED2=", "A=aa")
	if err == nil || !strings.Contains(string(out), "NEEDED is missing") {
		t.Errorf("empty NEEDED accepted: %v %s", err, out)
	}
}

func TestInterpolationRejections(t *testing.T) {
	env := func(v string) string {
		return "services:\n  a:\n    image: nginx\n    environment:\n      X: \"" + v + "\"\n"
	}
	for name, input := range map[string]string{
		"bad name":            env("${1A}"),
		"empty braces":        env("${}"),
		"unterminated":        env("${A"),
		"unterminated nested": env("${A:-${B}"),
		"bad operator":        env("${A:=x}"),
		"bare colon":          env("${A:}"),
		"substitution":        env("${A/x/y}"),
		"message variable":    env("${A:?${B}}"),
		"too deep":            env("${A:-${B:-${C:-${D:-${E:-${F:-x}}}}}}"),
		"env key":             "services:\n  a:\n    image: nginx\n    environment:\n      \"${K}\": v\n",
		"label key":           "services:\n  a:\n    image: nginx\n    labels:\n      \"${K}\": v\n",
		"service name":        "services:\n  \"${S}\":\n    image: nginx\n",
		"port split":          "services:\n  a:\n    image: nginx\n    ports: [\"${P:-1.2.3.4:80}:80\"]\n",
		"port range":          "services:\n  a:\n    image: nginx\n    ports: [\"${P}-90:80-90\"]\n",
		"mount target":        "services:\n  a:\n    image: nginx\n    volumes: [\"/a:/${D}\"]\n",
		"volume target":       "services:\n  a:\n    image: nginx\n    volumes: [\"data:/${D}\"]\nvolumes: {data: }\n",
		"mount prefix":        "services:\n  a:\n    image: nginx\n    volumes: [\"data-${D}:/d\"]\n",
		"duration":            "services:\n  a:\n    image: nginx\n    healthcheck: {test: [CMD, x], interval: \"${I}\"}\n",
		"restart":             "services:\n  a:\n    image: nginx\n    restart: \"${R}\"\n",
		"network mode":        "services:\n  a:\n    image: nginx\n    network_mode: \"${N}\"\n",
		"escape in port":      "services:\n  a:\n    image: nginx\n    ports: [\"$$1:80\"]\n",
	} {
		t.Run(name, func(t *testing.T) {
			out, err := Convert(strings.NewReader(input), "dill.pkl")
			if err == nil || out != nil {
				t.Fatalf("accepted: %s", out)
			}
			if !strings.HasPrefix(err.Error(), "compose line ") {
				t.Errorf("no location: %v", err)
			}
			if strings.Contains(err.Error(), "cost") {
				t.Errorf("diagnostic includes input: %v", err)
			}
		})
	}
}

func TestInterpolationPklShapes(t *testing.T) {
	for in, want := range map[string]string{
		"${V}":     `read("env:V")`,
		"$V":       `read("env:V")`,
		"a$$b":     `"a$b"`,
		"x-${V}-y": `"x-\(read("env:V"))-y"`,
		"${V:-d}":  `(let (v0 = read?("env:V")) if (v0 == null || v0.isEmpty) "d" else v0)`,
		"${V-d}":   `(read?("env:V") ?? "d")`,
		"${V:?m}":  `(let (v0 = read?("env:V")) if (v0 == null || v0.isEmpty) throw("required variable V is missing a value: m") else v0)`,
		"${V?m}":   `(read?("env:V") ?? throw("required variable V is missing a value: m"))`,
		"${V:+a}":  `(let (v0 = read?("env:V")) if (v0 != null && !v0.isEmpty) "a" else "")`,
		"${V+a}":   `(if (read?("env:V") != null) "a" else "")`,
		"${V:-$W}": `(let (v0 = read?("env:V")) if (v0 == null || v0.isEmpty) read("env:W") else v0)`,
	} {
		if got := pklValue(in); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
}
