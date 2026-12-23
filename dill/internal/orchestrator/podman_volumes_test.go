package orchestrator

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

func TestPodmanReadsTheVolumeListAgainWhenOneIsRemovedMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		failures   int
		reads      int
		fails      bool
	}{
		{"removed meanwhile", `{"cause":"no such volume","message":"no such volume","response":500}`, 2, 3, false},
		{"never complete", `{"cause":"no such volume","message":"no such volume","response":500}`, 100, podmanVolumeListTries, true},
		{"another failure", `{"cause":"database is locked","message":"database is locked","response":500}`, 1, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, conn := newContextTestEngine(t, context.Background())
			reads := 0
			conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
				if !strings.HasSuffix(r.URL.Path, "/volumes/json") {
					t.Errorf("unexpected request %s", r.URL.Path)
				}
				if reads++; reads <= tc.failures {
					failed := contextResponse(r, http.StatusInternalServerError, tc.body)
					failed.Header.Set("Content-Type", "application/json")
					return failed, nil
				}
				return contextResponse(r, http.StatusOK, `[{"Name":"app_data"}]`), nil
			})
			list, err := engine.listVolumes(context.Background(), nil)
			if (err != nil) != tc.fails || reads != tc.reads || !tc.fails && len(list) != 1 {
				t.Fatalf("err %v, %d reads, %d volumes", err, reads, len(list))
			}
		})
	}
}
