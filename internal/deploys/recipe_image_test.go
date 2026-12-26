package deploys

import (
	"slices"
	"testing"
)

// A setting of a template that holds an image is where its version is written.
func TestFindImageSetForATemplate(t *testing.T) {
	for _, line := range []string{`appImage = "ghost:6"`, `hidden appImage: ImageReference = "ghost:6"`} {
		places, one := FindImage(map[string]string{"compose.pkl": "amends \"web.pkl\"\n" + line + "\n"}, "ghost:6")
		if !one || !slices.Equal(places, []Place{{"compose.pkl", 2}}) {
			t.Error(line, places, one)
		}
	}
}
