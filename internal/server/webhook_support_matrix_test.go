package server

import (
	"context"
	"testing"

	"github.com/umayr/brine/internal/webhooks"
)

func TestLocalEngineAdmissionMatrixIsNotRuntimeQualification(t *testing.T) {
	t.Parallel()
	for _, engine := range []string{"docker", "podman"} {
		t.Run(engine, func(t *testing.T) {
			s, fs, _, _ := dispatcherServerOn(t, engine)
			if _, e := fs.Update("example", "config { engine = \""+engine+"\" }\n"); e != nil {
				t.Fatal(e)
			}
			st, _ := fs.Get("example")
			d := s.webhookDispatcher.(*webhookDispatcher)
			for _, action := range webhooks.Actions {
				grant := webhooks.Trigger{StackID: webhookStackID(st), TargetID: d.localTargetID(), Action: action}
				e := d.Validate(context.Background(), grant)
				if action == "git-sync" || action == webhooks.ActionGitPush {
					if e == nil {
						t.Fatal("workspace offered a Git action")
					}
				} else if e != nil {
					t.Fatal("ordinary local engine admission denied", engine, action, e)
				}
			}
		})
	}
}
