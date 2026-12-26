package orchestrator

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

// A container of the list that another program removes while Podman reads it is
// passed over; any other failure, or one that never ends, is not.
func TestPodmanPassesOverAContainerRemovedMeanwhile(t *testing.T) {
	const between = `{"cause":"no such container","message":"no container with ID a found in database: no such container","response":500}`
	for _, tc := range []struct {
		name    string
		answers []string // to the inspections of a, the last one again and again
		status  []int
		reads   int
		found   int
		fails   bool
	}{
		{"gone", []string{between, `{"cause":"no such container","message":"no such container","response":404}`}, []int{500, 404}, 2, 0, false},
		{"there after all", []string{between, `{"Id":"a","HostConfig":{"NetworkMode":"container:v"},"Mounts":[{"Type":"volume","Name":"data"}]}`}, []int{500, 200}, 2, 1, false},
		{"never settles", []string{between}, []int{500}, podmanContainerTries, 0, true},
		{"another failure", []string{`{"cause":"database is locked","message":"database is locked","response":500}`}, []int{500}, 1, 0, true},
	} {
		for reader, read := range map[string]func(*PodmanEngine) (int, error){
			"networks": func(p *PodmanEngine) (int, error) {
				list, err := p.NetworkConsumers(context.Background())
				return len(list), err
			},
			"mounts": func(p *PodmanEngine) (int, error) {
				list, err := p.ListComposeMounts(context.Background())
				return len(list), err
			},
		} {
			t.Run(tc.name+"/"+reader, func(t *testing.T) {
				engine, conn := newContextTestEngine(t, context.Background())
				reads := 0
				conn.Client.Transport = contextTransport(func(r *http.Request) (*http.Response, error) {
					if strings.HasSuffix(r.URL.Path, "/containers/json") {
						return contextResponse(r, 200, `[{"Id":"a","Names":["web"],"State":"running","Labels":{"com.docker.compose.project":"app","com.docker.compose.service":"web"}}]`), nil
					}
					if !strings.HasSuffix(r.URL.Path, "/containers/a/json") {
						t.Errorf("unexpected request %s", r.URL.Path)
					}
					i := min(reads, len(tc.answers)-1)
					reads++
					answer := contextResponse(r, tc.status[i], tc.answers[i])
					answer.Header.Set("Content-Type", "application/json")
					return answer, nil
				})
				found, err := read(engine)
				if (err != nil) != tc.fails || found != tc.found || reads != tc.reads {
					t.Fatalf("err %v, %d found, %d reads", err, found, reads)
				}
			})
		}
	}
}
