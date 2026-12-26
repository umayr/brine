package importer

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
)

// The values are those compose-go v2.18.0 reads from the same text.
func TestEnvFileValues(t *testing.T) {
	got, problems := parseEnvFile("\ufeff# c\r\n\r\n  A=plain value # comment\r\nexport B = spaced \nC=\nD='$x #y' # c\nE=\"q\\\"b\\\\n\\n#\"\nF=a#b\nG=a\"b'c\nH=1\nH=2\nI=back\\slash\nexport=1")
	want := map[string]string{"A": "plain value", "B": "spaced", "C": "", "D": "$x #y", "E": "q\"b\\n\n#",
		"F": "a#b", "G": "a\"b'c", "H": "2", "I": `back\slash`, "export": "1"}
	if len(problems) != 0 || !maps.Equal(got, want) {
		t.Fatalf("%q %v", got, problems)
	}
}

func TestEnvFileRefusesWhatIsNotCertain(t *testing.T) {
	for name, line := range map[string]string{
		"no value":             "hidden",
		"yaml form":            "A: hidden",
		"dotted name":          "a.b=hidden",
		"export alone":         "export =hidden",
		"variable":             "A=$hidden",
		"braced variable":      "A=${B:-hidden}",
		"nested variable":      "A=${B:-${C}}hidden",
		"variable in quotes":   `A="hidden $B"`,
		"escaped dollar":       `A="hidden\$"`,
		"unknown escape":       `A="hidden\x41"`,
		"backslash in single":  `A='hidden\'`,
		"text after quote":     `A="x" hidden`,
		"unclosed double":      `A="hidden`,
		"unclosed single":      `A='hidden`,
		"two lines":            "A=\"x\nhidden\"",
		"hash first":           "A= #hidden",
		"tab before hash":      "A=hidden\t#c",
		"lone carriage return": "A=hid\rden",
		"nul":                  "A=hid\x00den",
	} {
		_, problems := parseEnvFile("OK=1\n" + line + "\n")
		if len(problems) == 0 || problems[0].line != 2 || strings.Contains(problems[0].message, "hidden") {
			t.Errorf("%s: %+v", name, problems)
		}
	}
}

const envCompose = `services:
  web:
    image: web:${TAG}
    env_file: [.env, web.env]
    environment:
      FIXED: stays
  worker:
    image: web
    env_file:
      - path: worker.env
      - {path: ./extra.env, required: false}
`

var envGiven = map[string]string{
	".env":       "TAG=2\nSHARED=same\nMODE=project\nFIXED=hidden-fixed\n",
	"web.env":    "MODE=web-mode\nsmtp.host=x\n",
	"worker.env": "SHARED=same\nMODE=hidden-worker-mode\nTAG=other\nTz=UTC\n",
}

func TestEnvFilesBecomeVariables(t *testing.T) {
	given := maps.Clone(envGiven)
	given["web.env"] = "MODE=web-mode\nLATER=1\n"
	out, err := report(t, envCompose, Options{EnvFiles: given})
	if err != nil {
		t.Fatal(err)
	}
	web, worker, found := strings.Cut(string(out.Pkl), `["worker"]`)
	if !found {
		t.Fatal(string(out.Pkl))
	}
	// The first service keeps a name; one that gets another value is named after
	// itself. TAG is what ${TAG} reads, from .env, and the worker's is another.
	for service, wants := range map[string][]string{
		web:    {`["FIXED"] = "stays"`, `["SHARED"] = dill.required("SHARED")`, `["TAG"] = dill.required("TAG")`, `["MODE"] = dill.required("MODE")`},
		worker: {`["SHARED"] = dill.required("SHARED")`, `["TAG"] = dill.required("WORKER_TAG")`, `["MODE"] = dill.required("WORKER_MODE")`, `["Tz"] = dill.required("TZ")`},
	} {
		for _, want := range wants {
			if !strings.Contains(service, want) {
				t.Errorf("missing %s in:\n%s", want, service)
			}
		}
	}
	want := map[string]string{"TAG": "2", "SHARED": "same", "MODE": "web-mode", "LATER": "1",
		"WORKER_MODE": "hidden-worker-mode", "WORKER_TAG": "other", "TZ": "UTC"}
	if !maps.Equal(out.Values, want) {
		t.Errorf("values: %q", out.Values)
	}
	for _, note := range []string{"worker: MODE reads the variable WORKER_MODE.", "worker: TAG reads the variable WORKER_TAG.", "worker: Tz reads the variable TZ."} {
		if !slices.Contains(out.Notes, note) {
			t.Errorf("no note %q: %q", note, out.Notes)
		}
	}
	files := []EnvFile{{".env", true}, {"web.env", true}, {"worker.env", true}, {"extra.env", false}}
	if !slices.Equal(out.EnvFiles, files) {
		t.Errorf("files: %v", out.EnvFiles)
	}
	for _, value := range []string{"web-mode", "hidden"} {
		if strings.Contains(string(out.Pkl)+strings.Join(out.Notes, " "), value) {
			t.Errorf("%s is in the recipe:\n%s", value, out.Pkl)
		}
	}
}

// Only .env fills in ${...}: a value of another file must not reach it.
func TestEnvFileValueDoesNotFillAVariableOfTheComposeFile(t *testing.T) {
	out, err := report(t, "services:\n  a:\n    image: a:${TAG:-1}\n    env_file: a.env\n", Options{EnvFiles: map[string]string{"a.env": "TAG=from-file\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(out.Values, map[string]string{"A_TAG": "from-file"}) || !strings.Contains(string(out.Pkl), `dill.required("A_TAG")`) {
		t.Fatalf("%q\n%s", out.Values, out.Pkl)
	}
}

func TestEnvFileProblems(t *testing.T) {
	out, err := report(t, envCompose, Options{EnvFiles: map[string]string{"web.env": "A=1\nB=$hidden\n"}})
	var problems Problems
	if !errors.As(err, &problems) || out.Pkl != nil || out.Values != nil || len(out.EnvFiles) != 4 {
		t.Fatalf("%v %+v", err, out)
	}
	var got []string
	for _, p := range problems {
		got = append(got, p.Needs+p.File)
		if p.File != "" && p.Line != 2 || p.Line == 0 {
			t.Errorf("line: %+v", p)
		}
	}
	if !slices.Equal(got, []string{".env", "worker.env", "web.env"}) || strings.Contains(err.Error(), "hidden") {
		t.Errorf("%q: %v", got, err)
	}
	for _, body := range []string{"env_file: ${F}", "env_file: .", "env_file: [{path: a, format: raw}]", "env_file: [{required: true}]", "env_file: {path: a}"} {
		if _, err := report(t, "services:\n  a:\n    image: a\n    "+body+"\n", Options{EnvFiles: map[string]string{"a": "X=1"}}); err == nil {
			t.Errorf("%q accepted", body)
		}
	}
	// dill-import stores no variables, so it refuses as before.
	if _, err := report(t, "services:\n  a:\n    image: a\n    env_file: .env\n", Options{}); err == nil {
		t.Error("env_file accepted without somewhere to keep its values")
	}
}

func TestVariableNames(t *testing.T) {
	long := strings.Repeat("a", 80)
	for in, want := range map[string]string{"Tz": "TZ", "_x": "V__X", "1A": "V_1A", "smtp_host": "SMTP_HOST", "DILL_VAR_x": "V_DILL_VAR_X", long: strings.Repeat("A", 64)} {
		if got := variableFor(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
	// Two long names that differ past the limit stay apart.
	out, err := report(t, "services:\n  a:\n    image: a\n    env_file: .env\n", Options{EnvFiles: map[string]string{".env": long + "1=1\n" + long + "2=2\n" + long + "3=3\n"}})
	if err != nil || len(out.Values) != 3 {
		t.Fatalf("%v %v", out.Values, err)
	}
}
