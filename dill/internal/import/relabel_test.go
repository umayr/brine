package importer

import (
	"strings"
	"testing"
)

func TestSELinuxOptionsBecomeRelabel(t *testing.T) {
	const shared, private = `readOnly = true; relabel = "shared" }`, `readOnly = false; relabel = "private" }`
	for written, want := range map[string]string{
		`"/srv/app:/d:ro,z"`: shared,
		`"/srv/app:/d:Z"`:    private,
		`{type: bind, source: /srv/app, target: /d, read_only: true, bind: {selinux: z}}`: shared,
		`{type: bind, source: /srv/app, target: /d, bind: {selinux: Z}}`:                  private,
	} {
		out, err := convertService(t, "    volumes:\n      - "+written+"\n")
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %v\n%s", written, err, out)
		}
	}
	// A folder of the system keeps its label, and a volume of the engine has one.
	for volume, note := range map[string]string{
		"/etc/localtime:/etc/localtime:ro,z": "/etc/localtime belongs to the system",
		"data:/d:z":                          "the engine labels its own volumes",
		"data:/d:ro,Z":                       "the engine labels its own volumes",
	} {
		out, err := convertService(t, "    volumes: ['"+volume+"']\nvolumes: {data: }\n")
		if err != nil || strings.Contains(out, "relabel =") || !strings.Contains(out, note) || !strings.Contains(out, map[bool]string{true: "readOnly = true", false: "readOnly = false"}[strings.Contains(volume, ":ro")]) {
			t.Errorf("%s: %v\n%s", volume, err, out)
		}
	}
}
