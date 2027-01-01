package settingsfile_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/settingsfile"
)

func pkl(t *testing.T) string {
	t.Helper()
	name := os.Getenv("DILL_PKL_PATH")
	if name == "" {
		var err error
		if name, err = exec.LookPath("pkl"); err != nil {
			t.Skip("Pkl unavailable")
		}
	}
	return name
}

func load(t *testing.T, text string) (*settingsfile.File, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "brine.pkl")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return settingsfile.Load(t.Context(), pkl(t), path)
}

// The file that the documentation shows.
func TestExampleInDocs(t *testing.T) {
	example, err := os.ReadFile("testdata/brine.pkl")
	if err != nil {
		t.Fatal(err)
	}
	f, err := load(t, string(example))
	if err != nil {
		t.Fatal(err)
	}
	if !*f.Updates.Check || *f.Updates.WaitDays != 3 || *f.Backup.Keep != 7 || f.Backup.Every.Days() != 1 ||
		len(f.Groups["home"]) != 2 || f.Routines["Nightly backup"].Schedule.At != "04:00" || len(f.Routines["Nightly backup"].Steps) != 2 || f.Alerts["phone"].TokenFile != "/run/secrets/ntfy" || !*f.Metrics || f.Git.SubmoduleHosts != nil || f.Webhooks != nil {
		t.Fatalf("read %+v", f)
	}
}

// What Format writes is read back as it was, and pkl format changes nothing.
func TestFormat(t *testing.T) {
	no, days, hosts, tools := false, 0, []string{`a"\(b)`}, []string{}
	wait := settingsfile.Seconds(90 * 60)
	in := &settingsfile.File{
		Updates:     settingsfile.Updates{Check: &no, WaitDays: &days},
		Reliability: settingsfile.Reliability{AlertAfter: &wait},
		Git:         settingsfile.Git{SubmoduleHosts: &hosts},
		Groups:      map[string][]string{"home": {"files", "photos"}, "empty": {}},
		Routines: map[string]settingsfile.Routine{"weekly": {Schedule: &settingsfile.Schedule{At: "04:00", Day: "sun", Zone: "Europe/Berlin"},
			Steps: []settingsfile.Step{{Stop: []string{"local/files", "nas/photos"}, OnFailure: "continue"}, {Job: []string{"local/offsite/copy"}}, {Start: []string{"local/files"}, OnFailure: "ask"}}}},
		Foundations: []string{"nas/dns", "nas/auth"},
		Alerts: map[string]settingsfile.Alert{"chat": {Kind: "slack", WebhookURLFile: settingsfile.NotWritten},
			"mail": {Kind: "email", Server: "smtp.example.com", From: "a@example.com", To: []string{"b@example.com"}}},
		Destinations: map[string]settingsfile.Destination{"nas": {Kind: "restic", Address: "rest:https://nas.example.com/app",
			Variables: map[string]settingsfile.SecretReference{"AWS_SECRET_ACCESS_KEY": {}}}},
		Agents:   settingsfile.Agents{Tools: &tools},
		Metrics:  &no,
		Warnings: settingsfile.Warnings{NoBackup: &no, ChangedOutside: &no, DiskFull: &no, TriggerExpired: &no, NotNow: &no},
	}
	text := in.Format()
	if !strings.Contains(text, `// webhookUrlFile = `) {
		t.Fatalf("no line for the secret:\n%s", text)
	}
	formatted, err := exec.Command(pkl(t), "format", writeTemp(t, text)).Output()
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() != 11 {
		t.Fatal(err)
	}
	if string(formatted) != text {
		t.Errorf("pkl format gives:\n%s\nFormat wrote:\n%s", formatted, text)
	}
	out, err := load(t, text)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	if !reflect.DeepEqual(out.Groups["home"], in.Groups["home"]) || !reflect.DeepEqual(out.Foundations, in.Foundations) || !reflect.DeepEqual(*out.Git.SubmoduleHosts, hosts) ||
		*out.Updates.Check || *out.Updates.WaitDays != 0 || *out.Reliability.AlertAfter != wait || len(*out.Agents.Tools) != 0 ||
		out.Destinations["nas"].Keep != 7 || out.Destinations["nas"].ReadBackEvery.Days() != 30 || out.Alerts["chat"].WebhookURLFile != "" ||
		!reflect.DeepEqual(out.Warnings, in.Warnings) || !reflect.DeepEqual(out.Routines["weekly"].Schedule, in.Routines["weekly"].Schedule) ||
		!reflect.DeepEqual(out.Routines["weekly"].Steps[0].Stop, []string{"local/files", "nas/photos"}) || out.Routines["weekly"].Steps[1].OnFailure != "stop" || out.Routines["weekly"].Steps[2].OnFailure != "ask" {
		t.Fatalf("read back %+v from:\n%s", out, text)
	}
	if empty := (&settingsfile.File{}).Format(); empty != "amends \"brine:settings\"\n" {
		t.Errorf("no settings are written as %q", empty)
	}
}

func writeTemp(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "brine.pkl")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFoundationsAreReadInOrder(t *testing.T) {
	f, err := load(t, "amends \"brine:settings\"\nfoundations {\n  \"nas/dns\"\n  \"nas/auth\"\n}\n")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.Foundations, []string{"nas/dns", "nas/auth"}) {
		t.Fatalf("foundations %q", f.Foundations)
	}
}

func TestMistakes(t *testing.T) {
	const head = "amends \"brine:settings\"\n"
	for name, c := range map[string]struct{ text, says string }{
		"a value":        {head + "updates {\n  waitDays = 99\n}\n", "line 3"},
		"a name":         {head + "updats {}\n", "line 2"},
		"syntax":         {head + "updates {\n", "line "},
		"a typed secret": {head + "alerts {\n  [\"phone\"] {\n    kind = \"ntfy\"\n    token = \"synthetic-secret\"\n  }\n}\n", "line 5"},
		"a secret path":  {head + "alerts {\n  [\"phone\"] {\n    kind = \"ntfy\"\n    tokenFile = \"synthetic-secret\"\n  }\n}\n", "line 5"},
		"the network":    {head + "import \"https://example.com/x.pkl\"\nmetrics = x.metrics\n", "brine.pkl"},
		"the machine":    {head + "networks {\n  range = read(\"env:HOME\")\n}\n", "line 3"},
		"no amends":      {"metrics = true\n", "not a settings file"},
		"two actions":    {head + "routines {\n  [\"a\"] { steps { new { stop { \"local/a\" }; start { \"local/a\" } } } }\n}\n", "line 3"},
		"no action":      {head + "routines {\n  [\"a\"] { steps { new { onFailure = \"continue\" } } }\n}\n", "line 3"},
		"no steps":       {head + "routines {\n  [\"a\"] { steps {} }\n}\n", "line 3"},
		"a bare stack":   {head + "routines {\n  [\"a\"] { steps { new { stop { \"web\" } } } }\n}\n", "line 3"},
		"a job's name":   {head + "routines {\n  [\"a\"] { steps { new { job { \"local/web\" } } } }\n}\n", "line 3"},
		"a routine time": {head + "routines {\n  [\"a\"] { schedule { at = \"4:00\" }; steps { new { stop { \"local/web\" } } } }\n}\n", "line 3"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := load(t, c.text)
			if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), "synthetic-secret") {
				t.Fatalf("got %v, want %q", err, c.says)
			}
		})
	}
	if _, err := settingsfile.Load(t.Context(), pkl(t), filepath.Join(t.TempDir(), "absent.pkl")); err == nil {
		t.Fatal("a file that is not there was read")
	}
}

// Config managers often put a symlink where the file is expected.
func TestLinkedFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "real.pkl")
	if err := os.WriteFile(file, []byte("amends \"brine:settings\"\nmetrics = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "brine.pkl")
	if err := os.Symlink(file, link); err != nil {
		t.Fatal(err)
	}
	if _, err := settingsfile.Load(t.Context(), pkl(t), link); err != nil {
		t.Fatal(err)
	}
}

func TestMain(m *testing.M) {
	host.UseRelease("Brine", "")
	os.Exit(m.Run())
}
