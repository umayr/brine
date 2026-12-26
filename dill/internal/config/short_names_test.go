package config

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/schema"
)

func asRelease(t *testing.T, version string) {
	t.Helper()
	schema.UseRelease("Brine", version)
	t.Cleanup(func() { schema.UseRelease("Dill", "") })
}

const (
	long41, long42   = "package://pkg.ushd.ca/dill@0.41.0#/dill.pkl", "package://pkg.ushd.ca/dill@0.42.0#/dill.pkl"
	short41, short42 = "dill:schema@0.41.0", "dill:schema@0.42.0"
)

func short(version string) string { return "amends \"dill:schema@" + version + "\"\n" }

// Changing only the form of the first line changes nothing in what is deployed.
func TestShortNameMeansTheSame(t *testing.T) {
	asRelease(t, "v0.43.0")
	const rest = "import \"RESTIC\" as restic\nlocal kept = (restic) { address = \"/repo\" }\n" +
		"config { name = \"app\"; engine = \"docker\"; services { [\"web\"] { image = kept.image; stopGracePeriod = 5.s; memLimit = 64.mib; ports { new Port { target = 80 } } } } }\n"
	var results []string
	for _, text := range []string{
		amending("0.42.0") + strings.Replace(rest, "RESTIC", "package://pkg.ushd.ca/dill@0.42.0#/restic.pkl", 1),
		short("0.42.0") + strings.Replace(rest, "RESTIC", "dill:restic@0.42.0", 1),
		short("0.43.0") + strings.Replace(rest, "RESTIC", "dill:restic@0.41.0", 1),
		"amends \"dill:schema\"\n" + strings.Replace(rest, "RESTIC", "dill:restic", 1),
		short("0.42.0") + strings.Replace(rest, "RESTIC", "dill:restic", 1),
	} {
		c := confinedIn(t, map[string]string{"compose.pkl": text})
		cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
		if err != nil {
			t.Fatal(err)
		}
		cfg.Services["web"].BaseDir = ""
		results = append(results, resultOf(t, cfg))
	}
	if len(slices.Compact(slices.Clone(results))) != 1 {
		t.Errorf("the forms differ:\n%s", strings.Join(results, "\n"))
	}
}

// Only one of the files that make a recipe may have been brought up to date.
func TestVersionsWorkTogether(t *testing.T) {
	asRelease(t, "v0.43.0")
	shared := func(uri string) string {
		return "import \"" + uri + "\" as dill\n" +
			"health: dill.HealthCheck = new { test = new dill.ExecTest { argv { \"true\" } } }\n" +
			"function service(of: String): dill.Service = new { image = of; healthcheck = health }\n"
	}
	const uses = "import \"shared.pkl\"\nconfig { name = \"app\"; engine = \"docker\"; services { [\"web\"] = shared.service(\"busybox\"); [\"db\"] { image = \"busybox\"; healthcheck = shared.health } } }\n"
	for name, uris := range map[string][3]string{ // of the recipe or its template, and the shared file
		"short and short":              {short42, "", short41},
		"long and long":                {long42, "", long41},
		"long and short":               {long42, "", short41},
		"short and long":               {short42, "", long41},
		"short and no version":         {short42, "", "dill:schema"},
		"long and no version":          {long41, "", "dill:schema"},
		"no version and short":         {"dill:schema", "", short41},
		"no version and long":          {"dill:schema", "", long41},
		"no version in either":         {"dill:schema", "", "dill:schema"},
		"template":                     {short42, "template", short41},
		"long template":                {long41, "template", short42},
		"long template and no version": {long41, "template", "dill:schema"},
		"template without a version":   {"dill:schema", "template", short41},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"shared.pkl": shared(uris[2]), "compose.pkl": "amends \"" + uris[0] + "\"\n" + uses}
			if uris[1] != "" {
				// The template has a third version beside those of the other files.
				files["template.pkl"] = "amends \"" + uris[0] + "\"\nimport \"dill:schema@0.40.0\" as dill\nconfig { services { [\"extra\"] = new dill.Service { image = \"busybox\" } } }\n"
				files["compose.pkl"] = "amends \"template.pkl\"\n" + uses
			}
			c := confinedIn(t, files)
			cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
			if err != nil || cfg.Services["web"] == nil || cfg.Services["db"].HealthCheck == nil {
				t.Fatal(err)
			}
		})
	}
}

func TestShortNamesThatAreRefused(t *testing.T) {
	asRelease(t, "v0.43.0")
	const (
		tooNew   = "Written for Dill 0.44. This is 0.43: upgrade Brine."
		tooOld   = "Written for Dill 0.32. This one reads 0.33 and later: change that to 0.43.0 and check the plan."
		notAName = "Dill has only dill:schema, dill:restic and dill:rclone, each as it is or with a full version, as in dill:schema@0.43.0."
		built    = "config { name = \"app\"; services { [\"web\"] { image = \"busybox\" } } }\n"
	)
	importing := func(text string) map[string]string {
		return map[string]string{"compose.pkl": short("0.43.0") + "import \"shared.pkl\"\nconfig { name = \"app\"; services { [\"web\"] { image = shared.image } } }\n", "shared.pkl": text}
	}
	for name, test := range map[string]struct {
		files map[string]string
		file  string
		line  int
		want  string
	}{
		"too new":              {map[string]string{"compose.pkl": short("0.44.0") + built}, "compose.pkl", 1, tooNew},
		"too old":              {map[string]string{"compose.pkl": short("0.32.0") + built}, "compose.pkl", 1, tooOld},
		"half a version":       {map[string]string{"compose.pkl": "amends \"dill:schema@0.43\"\n" + built}, "compose.pkl", 1, notAName},
		"an empty version":     {map[string]string{"compose.pkl": "amends \"dill:schema@\"\n" + built}, "compose.pkl", 1, notAName},
		"unknown name":         {map[string]string{"compose.pkl": "amends \"dill:other\"\n" + built}, "compose.pkl", 1, notAName},
		"restic, too new":      {importing("\nimport \"dill:restic@0.44.0\" as restic\nimage = (restic) { address = \"/r\" }.image\n"), "shared.pkl", 2, tooNew},
		"shared":               {importing("\nimport \"dill:schema@0.44.0\" as dill\nlocal s = new dill.Service { image = \"busybox\" }\nimage = s.image\n"), "shared.pkl", 2, tooNew},
		"shared, long":         {importing("\nimport \"package://pkg.ushd.ca/dill@0.44.0#/dill.pkl\" as dill\nlocal s = new dill.Service { image = \"busybox\" }\nimage = s.image\n"), "shared.pkl", 2, tooNew},
		"shared, unused":       {importing("// first\n\nimport \"dill:schema@0.44.0\" as dill\nimage = \"busybox\"\n"), "shared.pkl", 3, tooNew},
		"shared, unused, long": {importing("import \"package://pkg.ushd.ca/dill@0.32.0#/dill.pkl\" as dill\nimage = \"busybox\"\n"), "shared.pkl", 1, tooOld},
		// A recipe without a version does not take the check from the others.
		"shared, recipe without a version": {map[string]string{
			"compose.pkl": "amends \"dill:schema\"\nimport \"shared.pkl\"\nconfig { name = \"app\"; services { [\"web\"] { image = shared.image } } }\n",
			"shared.pkl":  "import \"dill:schema@0.44.0\" as dill\nimage = \"busybox\"\n"}, "shared.pkl", 1, tooNew},
	} {
		t.Run(name, func(t *testing.T) {
			c := confinedIn(t, test.files)
			_, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
			var failed *EvaluatorError
			if !errors.As(err, &failed) || !strings.Contains(err.Error(), test.want) || len(failed.Diagnostics) == 0 || failed.Diagnostics[0] != (Diagnostic{File: test.file, Line: test.line, Message: test.want}) {
				t.Errorf("%v\n%+v", err, failed)
			}
		})
	}
}

// The reader has only the schema: it is no way to a file or an address.
func TestShortNamesReachNothingElse(t *testing.T) {
	asRelease(t, "v0.43.0")
	for _, uri := range []string{"dill:/etc/hosts", "dill:../secret.pkl", "dill:schema@0.43.0/../x", "dill:https://example.org/x.pkl", "dill:schema@0.43.0?x"} {
		c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + "import \"" + uri + "\" as x\nconfig { name = x.name; services {} }\n"})
		if _, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl")); err == nil || !strings.Contains(err.Error(), "Dill has only dill:schema") {
			t.Errorf("%s: %v", uri, err)
		}
	}
	c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + "config { name = read(\"dill:schema@0.43.0\").text; services {} }\n"})
	if _, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl")); err == nil {
		t.Error("a short name was read as a file")
	}
}

func TestImportsLeavesOutShortNames(t *testing.T) {
	c := confinedIn(t, map[string]string{"compose.pkl": short("0.33.0") + "import \"shared.pkl\"\nconfig { services = shared.x }\n", "shared.pkl": "import \"dill:schema\" as dill\nx = new Mapping<String, dill.Service> {}\n"})
	files, err := c.Imports(t.Context(), filepath.Join(c.Root, "compose.pkl"))
	if err != nil || len(files) != 1 || files[0] != "shared.pkl" {
		t.Error(files, err)
	}
}
