package host

import (
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

// An environment value that is the name of the stack, of a service or of a
// container is not hidden in detail text; every other value still is.
func TestKnownValuesLeaveTheNamesOfTheStack(t *testing.T) {
	t.Parallel()
	evaluated := []byte(`{"name":"artifact-server","services":{
		"artifact-server":{"image":"x","environment":{"CLIENT_ID":"artifact-server","TOKEN":"planted-secret","PEER":"cache","BOX":"artifact-box","services":"not-a-name"}},
		"cache":{"image":"x","containerName":"artifact-box","environment":{"UPSTREAM":"artifact-server_artifact-server"}}}}`)
	values := config.KnownValues(map[string]string{"CLIENT_ID": "artifact-server", "OTHER": "planted-variable"}, evaluated,
		"artifact-server", "artifact-server_artifact-server")
	text := detail("bind /mnt/x/artifact-server of cache in artifact-box and artifact-server_artifact-server: planted-secret planted-variable not-a-name", values)
	for _, shown := range []string{"/mnt/x/artifact-server", "cache", "artifact-box", "artifact-server_artifact-server"} {
		if !strings.Contains(text, shown) {
			t.Errorf("%q was hidden: %s", shown, text)
		}
	}
	for _, hidden := range []string{"planted-secret", "planted-variable", "not-a-name"} {
		if strings.Contains(text, hidden) {
			t.Errorf("%q was shown: %s", hidden, text)
		}
	}
}
