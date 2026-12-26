package importer

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

const pinInput = `services:
  app:
    image: nginx
    volumes: ["data:/data", "plain:/plain", "named:/named", "tuned:/tuned", "ext:/ext"]
volumes:
  data:
  plain: {}
  named: {name: engine-named}
  tuned:
    driver: local
    driver_opts: {type: nfs}
    labels: {a: b}
  ext: {external: true, name: shared-ext}
`

func TestPinVolumes(t *testing.T) {
	out, err := convertWith(t, strings.NewReader(pinInput), "dill.pkl", Options{Project: "shop", PinVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	text := string(out)
	for _, want := range []string{
		"  // Pins the existing Compose volume shop_data: retained by Dill",
		`["data"] { ownership = "external"; engineName = "shop_data" }`,
		`["plain"] { ownership = "external"; engineName = "shop_plain" }`,
		`["named"] { ownership = "external"; engineName = "engine-named" }`,
		"Pins the existing Compose volume engine-named",
		`["tuned"] { ownership = "external"; engineName = "shop_tuned" }`,
		"dropped because external volumes cannot set them: driver, driver_opts, labels.",
		`["ext"] { ownership = "external"; engineName = "shared-ext" }`,
	} {
		if !has(text, want) {
			t.Errorf("missing %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "driver =") || strings.Contains(text, "driverOptions") || strings.Contains(text, "labels {") {
		t.Errorf("creation settings leaked into external volumes:\n%s", text)
	}
	if strings.Contains(text, "Pins the existing Compose volume shared-ext") {
		t.Errorf("already-external volume must not get a pin comment")
	}
	again, err := convertWith(t, strings.NewReader(pinInput), "dill.pkl", Options{Project: "shop", PinVolumes: true})
	if err != nil || string(again) != text {
		t.Fatalf("not deterministic: %v", err)
	}
}

func TestPinVolumesProjectSources(t *testing.T) {
	// The top-level name is the default project; the flag overrides it.
	named := "name: fromfile\n" + pinInput
	out, err := convertWith(t, strings.NewReader(named), "dill.pkl", Options{PinVolumes: true})
	if err != nil || !strings.Contains(string(out), `engineName = "fromfile_data"`) {
		t.Fatalf("top-level name default: %v\n%s", err, out)
	}
	out, err = convertWith(t, strings.NewReader(named), "dill.pkl", Options{Project: "override", PinVolumes: true})
	if err != nil || !strings.Contains(string(out), `engineName = "override_data"`) || strings.Contains(string(out), "fromfile_") {
		t.Fatalf("flag override: %v\n%s", err, out)
	}
}

func TestPinVolumesRequiresProject(t *testing.T) {
	out, err := convertWith(t, strings.NewReader(pinInput), "dill.pkl", Options{PinVolumes: true})
	if err != ErrProjectRequired || out != nil {
		t.Fatalf("got %v, %q", err, out)
	}
	for _, project := range []string{"Shop", "-x", "a b", "a.b", "a/b"} {
		if _, err := convertWith(t, strings.NewReader(pinInput), "dill.pkl", Options{Project: project, PinVolumes: true}); err == nil {
			t.Errorf("accepted project %q", project)
		}
	}
	// An uppercase top-level name is a valid Dill stack name but not a Compose project.
	if _, err := convertWith(t, strings.NewReader("name: Shop\n"+pinInput), "dill.pkl", Options{PinVolumes: true}); err == nil {
		t.Error("accepted uppercase top-level name as project")
	}
}

func TestPinVolumesCollision(t *testing.T) {
	in := "services: {a: {image: nginx}}\nvolumes:\n  data:\n  other: {name: shop_data}\n"
	if _, err := convertWith(t, strings.NewReader(in), "dill.pkl", Options{Project: "shop", PinVolumes: true}); err == nil {
		t.Fatal("colliding pinned names accepted")
	}
}

func TestWithoutPinVolumesOutputUnchanged(t *testing.T) {
	plain, err := Convert(t, strings.NewReader(pinInput), "dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	withProject, err := convertWith(t, strings.NewReader(pinInput), "dill.pkl", Options{Project: "shop"})
	if err != nil || string(plain) != string(withProject) {
		t.Fatalf("project alone must not change output: %v", err)
	}
	if strings.Contains(string(plain), "Pins the existing") || strings.Contains(string(plain), "shop_") {
		t.Fatal("unpinned output mentions pins")
	}
}

func TestPinnedOutputEvaluates(t *testing.T) {
	pkl := pinnedPkl(t)
	schema, err := filepath.Abs(filepath.Join("..", "..", "dill.pkl"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := convertWith(t, strings.NewReader(pinInput), schema, Options{Project: "shop", PinVolumes: true})
	if err != nil {
		t.Fatal(err)
	}
	file := writeRecipe(t, out)
	encoded, err := evalWith(t, pkl, file)
	if err != nil {
		t.Fatalf("pkl eval: %v\n%s\n%s", err, encoded, out)
	}
	var result struct {
		Config struct {
			Volumes map[string]struct{ Ownership, Name string }
		}
	}
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatal(err)
	}
	for key, name := range map[string]string{"data": "shop_data", "plain": "shop_plain", "named": "engine-named", "tuned": "shop_tuned", "ext": "shared-ext"} {
		if v := result.Config.Volumes[key]; v.Ownership != "external" || v.Name != name {
			t.Errorf("volume %s = %+v, want external %s", key, v, name)
		}
	}
}
