package pkl

import (
	"io/fs"
	"slices"
	"testing"
)

func TestTemplateSettings(t *testing.T) {
	files := map[string]string{
		"shared/base.pkl": "open module base\nextends \"dill:schema\"\n\n/// Zone of its clock.\nhidden zone: String = \"UTC\"\n",
		"shared/web.pkl": "open module web\nextends \"base.pkl\"\n\n/// The image.\n/// With its tag.\nhidden appImage: ImageReference\nhidden inside: Int(isBetween(1, 65535))\n" +
			"local own: String = \"\"\nservices {\n  [\"web\"] { image = appImage }\n}\n",
		"blog/compose.pkl": "amends \"../shared/web.pkl\"\nname = \"blog\"\n",
	}
	read := func(name string) (string, error) {
		if src, ok := files[name]; ok {
			return src, nil
		}
		return "", fs.ErrNotExist
	}
	want := []Setting{{"appImage", "ImageReference", "The image.\nWith its tag."}, {"inside", "Int(isBetween(1, 65535))", ""}, {"zone", "String", "Zone of its clock."}}
	if got := TemplateSettings("blog/compose.pkl", read); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}
