package importer

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func pinnedPkl(t *testing.T) string {
	t.Helper()
	pkl, err := findPkl()
	if err != nil {
		if os.Getenv("PKL") != "" {
			t.Fatal(err)
		}
		t.Skip(err)
	}
	return pkl
}

func convertFile(t *testing.T, input string) string {
	t.Helper()
	out, err := Convert(t, strings.NewReader(input), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	return writeRecipe(t, out)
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
	// Overrides, empty values and the alternative forms. A variable set to
	// nothing is nothing, where Compose's :- would take the default.
	out, err = evalWith(t, pkl, file, append(base, "TAG=15", "OWNER=", "EXTRA=1", "PLUS=", "DEF=", "DEF2=", "B=bb")...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s = decodeInterp(t, out)
	if s.Image != "postgres:15" || s.User != "1000" || s.Labels["owner"] != "" || s.Labels["extra"] != "yes" || s.Labels["plus"] != "set" || s.Environment["DEF"] != "" || s.Environment["DEF2"] != "" {
		t.Errorf("overrides: %+v", s)
	}
}

func TestInterpolationFailsClosedNamingVariable(t *testing.T) {
	pkl := pinnedPkl(t)
	file := convertFile(t, interpolationCompose)
	base := []string{"PG_USR=admin", "PASS=topsecretvalue", "NEEDED=n", "NEEDED2=n2", "A=aa"}
	for _, tc := range []struct{ drop, want string }{
		{"PASS", "needs the variable PASS"},
		{"PG_USR", "needs the variable PG_USR"},
		{"NEEDED", "needs the variable NEEDED"},
		{"NEEDED2", "needs the variable NEEDED2"},
		{"A", "needs the variable A"},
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
			out, err := Convert(t, strings.NewReader(input), "dill.pkl")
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
		"${V}":           `dill.required("V")`,
		"$V":             `dill.required("V")`,
		"a$$b":           `"a$b"`,
		"x-${V}-y":       `"x-\(dill.required("V"))-y"`,
		"${V:-d}":        `dill.variable("V", "d")`,
		"${V-d}":         `dill.variable("V", "d")`,
		"${V:?m}":        `dill.required("V")`,
		"${V?m}":         `dill.required("V")`,
		"${V:+a}":        `whenFilled(dill.optional("V"), "a")`,
		"${V+a}":         `whenGiven(dill.optional("V"), "a")`,
		"${V:-$W}":       `dill.variable("V", dill.variable("W", ""))`,
		"${V:-${W:?m}}":  `dill.optional("V") ?? dill.required("W")`,
		"${V:-${W:-x}}":  `dill.variable("V", dill.variable("W", "x"))`,
		"a-${V:-${W?}}":  `"a-\(dill.optional("V") ?? dill.required("W"))"`,
		"${V:-a-${W:?}}": `dill.optional("V") ?? "a-\(dill.required("W"))"`,
	} {
		if got := (&recipe{}).value(in).flat(); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
	// A variable that must be set cannot be in an argument that is always read.
	if err := checkTemplate("${V+${W:?m}}"); err == nil {
		t.Error("accepted")
	}
}
