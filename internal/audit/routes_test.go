package audit

import "testing"

func TestHostQueryRoutesAreAudited(t *testing.T) {
	for key := range hostQuery {
		if _, ok := Routes[key]; !ok {
			t.Errorf("%s names a host but is not in Routes", key)
		}
	}
}
