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
	long43, long44   = "package://pkg.ushd.ca/dill@0.43.0#/dill.pkl", "package://pkg.ushd.ca/dill@0.44.0#/dill.pkl"
	short43, short44 = "dill:schema@0.43.0", "dill:schema@0.44.0"
)

func short(version string) string { return "amends \"dill:schema@" + version + "\"\n" }

// Changing only the form of the first line changes nothing in what is deployed.
func TestShortNameMeansTheSame(t *testing.T) {
	asRelease(t, "v0.45.0")
	const rest = "import \"HELPERS\" as dill\nlocal kept = (dill.restic) { address = \"/repo\" }\n" +
		"name = \"app\"; engine = \"docker\"; services { [\"web\"] { image = kept.image; stopGracePeriod = 5.s; memLimit = 64.mib; ports { [\"web\"] { target = 80 } } } }\n"
	var results []string
	for _, text := range []string{
		amending("0.44.0") + strings.Replace(rest, "HELPERS", "package://pkg.ushd.ca/dill@0.44.0#/helpers.pkl", 1),
		short("0.44.0") + strings.Replace(rest, "HELPERS", "dill:helpers@0.44.0", 1),
		short("0.45.0") + strings.Replace(rest, "HELPERS", "dill:helpers@0.43.0", 1),
		"amends \"dill:schema\"\n" + strings.Replace(rest, "HELPERS", "dill:helpers", 1),
		short("0.44.0") + strings.Replace(rest, "HELPERS", "dill:helpers", 1),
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

// A template with settings of its own extends the schema, by either name, and a
// stack that amends it fills them in. The variables arrive as their own types.
func TestTemplateExtendsTheSchema(t *testing.T) {
	asRelease(t, "v0.43.0")
	for _, schema := range []string{"dill:schema", short43, long43} {
		c := confinedIn(t, map[string]string{
			"web.pkl": "open module web\nextends \"" + schema + "\"\nimport \"dill:helpers\" as dill\nhidden appImage: ImageReference\n" +
				"services { [\"web\"] { image = appImage; ports { [\"web\"] { target = 80; published = dill.variable(\"PORT\", 8080) } } } }\n",
			"compose.pkl": "amends \"web.pkl\"\nappImage = \"busybox\"\nservices { [\"web\"] { ports { [\"web\"] { hostIp = \"127.0.0.1\" } } } }\n",
		})
		c.Variables = map[string]string{"DILL_VAR_PORT": "9000"}
		cfg, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
		if err != nil {
			t.Fatalf("%s: %v", schema, err)
		}
		ports, err := NormalizePorts(cfg.Services["web"].Ports)
		if err != nil || len(ports) != 1 || ports[0].Published != "9000" || ports[0].HostIP != "127.0.0.1" {
			t.Errorf("%s: %+v %v", schema, ports, err)
		}
	}
}

func TestRecipeVariables(t *testing.T) {
	const recipe = "amends \"dill:schema\"\nimport \"dill:helpers\" as dill\nservices { [\"web\"] { image = \"busybox\"; "
	load := func(body string, set map[string]string) (*DillConfig, error) {
		c := confinedIn(t, map[string]string{"compose.pkl": recipe + body + " } }\n"})
		c.Variables = set
		return c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl"))
	}
	const body = `init = dill.variable("INIT", false); pidsLimit = dill.variable("PIDS", 10); user = dill.variable("AS", "1000"); workingDir = dill.optional("IN"); hostname = dill.required("HOST")`
	cfg, err := load(body, map[string]string{"DILL_VAR_HOST": "a"})
	if err != nil {
		t.Fatal(err)
	}
	web := cfg.Services["web"]
	if *web.Init || *web.PidsLimit != 10 || web.User != "1000" || web.WorkingDir != "" || web.Hostname != "a" {
		t.Errorf("unset: %+v", web)
	}
	cfg, err = load(body, map[string]string{"DILL_VAR_INIT": "true", "DILL_VAR_PIDS": "20", "DILL_VAR_AS": "0", "DILL_VAR_IN": "/srv", "DILL_VAR_HOST": "b"})
	if err != nil {
		t.Fatal(err)
	}
	web = cfg.Services["web"]
	if !*web.Init || *web.PidsLimit != 20 || web.User != "0" || web.WorkingDir != "/srv" || web.Hostname != "b" {
		t.Errorf("set: %+v", web)
	}
	for want, set := range map[string]map[string]string{
		"The stack needs the variable HOST.":        {},
		"The variable PIDS must be a whole number.": {"DILL_VAR_HOST": "a", "DILL_VAR_PIDS": "many"},
		"The variable INIT must be true or false.":  {"DILL_VAR_HOST": "a", "DILL_VAR_INIT": "perhaps"},
	} {
		if _, err := load(body, set); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", want, err)
		}
	}
}

// Only one of the files that make a recipe may have been brought up to date.
func TestVersionsWorkTogether(t *testing.T) {
	asRelease(t, "v0.45.0")
	shared := func(uri string) string {
		return "import \"" + uri + "\" as dill\n" +
			"health: dill.HealthCheck = new { test { \"true\" } }\n" +
			"function service(of: String): dill.Service = new { image = of; healthcheck = health }\n"
	}
	const uses = "import \"shared.pkl\"\nname = \"app\"; engine = \"docker\"; services { [\"web\"] = shared.service(\"busybox\"); [\"db\"] { image = \"busybox\"; healthcheck = shared.health } }\n"
	for name, uris := range map[string][3]string{ // of the recipe or its template, and the shared file
		"short and short":              {short44, "", short43},
		"long and long":                {long44, "", long43},
		"long and short":               {long44, "", short43},
		"short and long":               {short44, "", long43},
		"short and no version":         {short44, "", "dill:schema"},
		"long and no version":          {long43, "", "dill:schema"},
		"no version and short":         {"dill:schema", "", short43},
		"no version and long":          {"dill:schema", "", long43},
		"no version in either":         {"dill:schema", "", "dill:schema"},
		"template":                     {short44, "template", short43},
		"long template":                {long43, "template", short44},
		"long template and no version": {long43, "template", "dill:schema"},
		"template without a version":   {"dill:schema", "template", short43},
	} {
		t.Run(name, func(t *testing.T) {
			files := map[string]string{"shared.pkl": shared(uris[2]), "compose.pkl": "amends \"" + uris[0] + "\"\n" + uses}
			if uris[1] != "" {
				// The template has a third version beside those of the other files.
				files["template.pkl"] = "amends \"" + uris[0] + "\"\nimport \"dill:schema@0.45.0\" as dill\nservices { [\"extra\"] = new dill.Service { image = \"busybox\" } }\n"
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
		tooOld   = "Written for Dill 0.42. This one reads 0.43 and later, which write recipes another way: change that to 0.43.0 and rewrite the rest as the recipe reference shows."
		notAName = "Dill has only dill:schema and dill:helpers, each as it is or with a full version, as in dill:schema@0.43.0."
		built    = "name = \"app\"; services { [\"web\"] { image = \"busybox\" } }\n"
	)
	importing := func(text string) map[string]string {
		return map[string]string{"compose.pkl": short("0.43.0") + "import \"shared.pkl\"\nname = \"app\"; services { [\"web\"] { image = shared.image } }\n", "shared.pkl": text}
	}
	for name, test := range map[string]struct {
		files map[string]string
		file  string
		line  int
		want  string
	}{
		"too new":              {map[string]string{"compose.pkl": short("0.44.0") + built}, "compose.pkl", 1, tooNew},
		"too old":              {map[string]string{"compose.pkl": short("0.42.0") + built}, "compose.pkl", 1, tooOld},
		"half a version":       {map[string]string{"compose.pkl": "amends \"dill:schema@0.43\"\n" + built}, "compose.pkl", 1, notAName},
		"an empty version":     {map[string]string{"compose.pkl": "amends \"dill:schema@\"\n" + built}, "compose.pkl", 1, notAName},
		"unknown name":         {map[string]string{"compose.pkl": "amends \"dill:other\"\n" + built}, "compose.pkl", 1, notAName},
		"a name of before":     {importing("\nimport \"dill:restic\" as restic\nimage = (restic) { address = \"/r\" }.image\n"), "shared.pkl", 2, notAName},
		"helpers, too new":     {importing("\nimport \"dill:helpers@0.44.0\" as dill\nimage = (dill.restic) { address = \"/r\" }.image\n"), "shared.pkl", 2, tooNew},
		"shared":               {importing("\nimport \"dill:schema@0.44.0\" as dill\nlocal s = new dill.Service { image = \"busybox\" }\nimage = s.image\n"), "shared.pkl", 2, tooNew},
		"shared, long":         {importing("\nimport \"package://pkg.ushd.ca/dill@0.44.0#/dill.pkl\" as dill\nlocal s = new dill.Service { image = \"busybox\" }\nimage = s.image\n"), "shared.pkl", 2, tooNew},
		"shared, unused":       {importing("// first\n\nimport \"dill:schema@0.44.0\" as dill\nimage = \"busybox\"\n"), "shared.pkl", 3, tooNew},
		"shared, unused, long": {importing("import \"package://pkg.ushd.ca/dill@0.42.0#/dill.pkl\" as dill\nimage = \"busybox\"\n"), "shared.pkl", 1, tooOld},
		// A recipe without a version does not take the check from the others.
		"shared, recipe without a version": {map[string]string{
			"compose.pkl": "amends \"dill:schema\"\nimport \"shared.pkl\"\nname = \"app\"; services { [\"web\"] { image = shared.image } }\n",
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
		c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + "import \"" + uri + "\" as x\nname = x.name\n"})
		if _, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl")); err == nil || !strings.Contains(err.Error(), "Dill has only dill:schema") {
			t.Errorf("%s: %v", uri, err)
		}
	}
	c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + "name = read(\"dill:schema@0.43.0\").text\n"})
	if _, err := c.Load(t.Context(), filepath.Join(c.Root, "compose.pkl")); err == nil {
		t.Error("a short name was read as a file")
	}
}

func TestImportsLeavesOutShortNames(t *testing.T) {
	c := confinedIn(t, map[string]string{"compose.pkl": short("0.43.0") + "import \"shared.pkl\"\nservices = shared.x\n", "shared.pkl": "import \"dill:schema\" as dill\nx = new Mapping<String, dill.Service> {}\n"})
	files, err := c.Imports(t.Context(), filepath.Join(c.Root, "compose.pkl"))
	if err != nil || len(files) != 1 || files[0] != "shared.pkl" {
		t.Error(files, err)
	}
}
