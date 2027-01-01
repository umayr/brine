//go:build linux || darwin

package host_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/host"
)

// What an app says into the result of a request holds no value of the recipe
// and nothing of a secret file. Where a secret file cannot be read, the line is
// left out.
func TestWhatAnAppSaysHidesSecretFiles(t *testing.T) {
	t.Parallel()
	const inFile, set = "made-up-key-in-a-file", "synthetic-token-1234"
	owner := `uid = ` + strconv.Itoa(os.Getuid()) + `; gid = ` + strconv.Itoa(os.Getgid())
	recipe := `amends "../dill.pkl"
name = "app"
engine = "docker"
secrets { "api-key" }
services {
  ["game"] { image = "game:" + read("env:VERSION"); restart = "no"; environment { ["TOKEN"] = "` + set + `" }
    secrets { ["api-key"] { ` + owner + ` } }
    hooks { canStop { "idle" }; beforeStop { "save" }; afterStart { "open" } } }
}
jobs {
  ["idle"] { runIn = "game"; command { "idle" } }
  ["save"] { runIn = "game"; command { "save" } }
  ["open"] { runIn = "game"; command { "open" } }
}
`
	for job, action := range map[string]host.Action{"idle": host.Stop, "save": host.Stop, "open": host.Restart} {
		for name, lost := range map[string]bool{"read": false, "cannot be read": true} {
			t.Run(job+", "+name, func(t *testing.T) {
				t.Parallel()
				var dir string
				r := newUpRig(t, recipe, nil, func(o *host.Options) { dir = o.SecretsDir })
				r.timeout = unhurried
				grant := host.SecretGrant{Name: "api-key", UID: int64(os.Getuid()), GID: int64(os.Getgid()), Mode: 0o400}
				if err := r.h.WriteSecret(context.Background(), "app", grant, []byte(inFile+"\n")); err != nil {
					t.Fatal(err)
				}
				r.up()
				r.set(func(e *upEngine) {
					e.execs = func(_ *upContainer, command []string) execEnds {
						if command[0] != job {
							return execEnds{}
						}
						if lost {
							if err := os.Remove(filepath.Join(dir, "app", "api-key")); err != nil {
								t.Error(err)
							}
						}
						return execEnds{code: 1, out: "key " + inFile + " token " + set + "\n"}
					}
				})
				res, err := r.send(r.action(action))
				if err == nil {
					t.Fatal("succeeded")
				}
				said, _ := json.Marshal([]any{res, err.Error(), detailOf(err), r.h.FailedOutput(res.RequestID)})
				for _, value := range []string{inFile, set} {
					if strings.Contains(string(said), value) {
						t.Fatal("shown: ", string(said))
					}
				}
				want := "key [redacted] token [redacted]"
				if lost {
					want = "left out"
				}
				if !strings.Contains(detailOf(err), want) {
					t.Fatal(detailOf(err))
				}
			})
		}
	}
}
