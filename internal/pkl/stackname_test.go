package pkl

import "testing"

func TestWithStackName(t *testing.T) {
	t.Parallel()
	const head = "amends \"dill:schema@0.43.0\"\n\nimport \"dill:helpers\" as dill\n"
	for name, tc := range map[string]struct{ src, want string }{
		"the placeholder": {
			head + "\nname = \"my-app\"\nservices {}\n",
			head + "\nname = \"immich\"\nservices {}\n",
		},
		"an empty name": {
			head + "\nname   = \"\"\n",
			head + "\nname = \"immich\"\n",
		},
		"a chosen name": {
			head + "\nname = \"custom\"\n",
			head + "\nname = \"custom\"\n",
		},
		"none, and one in a block": {
			head + "\nservices {\n  [\"web\"] {\n    labels {\n      name = \"x\"\n    }\n  }\n}\n",
			head + "\nname = \"immich\"\n\nservices {\n  [\"web\"] {\n    labels {\n      name = \"x\"\n    }\n  }\n}\n",
		},
		"nothing after the first line": {
			"amends \"../web.pkl\"",
			"amends \"../web.pkl\"\n\nname = \"immich\"",
		},
		"not a recipe": {"services {}\n", "services {}\n"},
	} {
		if got := WithStackName(tc.src, "immich"); got != tc.want {
			t.Errorf("%s:\n%q\nwant\n%q", name, got, tc.want)
		}
	}
}
