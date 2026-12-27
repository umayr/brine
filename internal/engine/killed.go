package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"
)

// A stop that the program ignored, a kill and running out of memory all leave
// exit code 137. What the engine knows beyond the code is one more read, made
// once for each such end.
const (
	KilledByStop   = "stop"
	KilledByMemory = "out_of_memory"
)

const (
	killedCode    = 137
	killedTimeout = 2 * time.Second // for all of one list's reads
	killedReaders = 8
	killedRetry   = time.Minute // after one that failed
	killedKept    = 24 * time.Hour
)

type killedAnswer struct {
	why    string
	failed bool
	// at is when a list that still showed this end was asked for, or when the
	// read failed.
	at time.Time
}

var exitCodePattern = regexp.MustCompile(`\((-?\d+)\)`)

// ExitCode reads the code from a Docker-style status such as "Exited (137) 3 minutes ago".
// It reports false when the text carries none, so a missing code is never read as 0.
func ExitCode(status string) (int, bool) {
	m := exitCodePattern.FindStringSubmatch(status)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

var (
	// Of an end it did not note, as after a reboot, Podman says "292 years ago".
	agoPattern = regexp.MustCompile(`\) (\d{1,2}|About an?) (second|minute|hour|day|week|month|year)s? ago$`)
	agoUnits   = map[string]time.Duration{"second": time.Second, "minute": time.Minute, "hour": time.Hour,
		"day": 24 * time.Hour, "week": 7 * 24 * time.Hour, "month": 30 * 24 * time.Hour, "year": 365 * 24 * time.Hour}
)

// EndedAgo is how long ago a container ended, in the rounded words of its
// status, or zero when that is not said or under a second.
func EndedAgo(status string) time.Duration {
	m := agoPattern.FindStringSubmatch(status)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		n = 1
	}
	return time.Duration(n) * agoUnits[m[2]]
}

// explainKilled sets Killed on the containers that ended with 137. An answer is
// kept for as long as the container has not run again: one that ended longer ago
// than it was last listed is still at the same end. listed is when rows were
// asked for, or zero for rows that do not come from the engine's own list.
func (e *DockerEngine) explainKilled(ctx context.Context, rows []ContainerInfo, listed time.Time) {
	now := time.Now().Round(0) // the engine's words go by the clock on the wall
	var ask []*ContainerInfo
	e.killedMu.Lock()
	for id, a := range e.killed {
		if now.Sub(a.at) > killedKept {
			delete(e.killed, id)
		}
	}
	for i := range rows {
		c := &rows[i]
		if code, ok := ExitCode(c.Status); c.State != "exited" || !ok || code != killedCode {
			continue
		}
		a, known := e.killed[c.ID]
		switch {
		// "2 hours" is said from an hour and a half on.
		case known && !a.failed && now.Sub(a.at) < EndedAgo(c.Status)*3/4:
			c.Killed = a.why
			if !listed.IsZero() {
				a.at = listed
				e.killed[c.ID] = a
			}
		case known && a.failed && now.Sub(a.at) < killedRetry:
		default:
			ask = append(ask, c)
		}
	}
	e.killedMu.Unlock()
	if len(ask) == 0 {
		return
	}
	if listed.IsZero() {
		listed = now
	}
	reading, cancel := context.WithTimeout(ctx, cmp.Or(e.killedWait, killedTimeout))
	defer cancel()
	slots := make(chan struct{}, killedReaders)
	var reads sync.WaitGroup
	for _, c := range ask {
		slots <- struct{}{}
		reads.Go(func() {
			defer func() { <-slots }()
			why, err := e.whyKilled(reading, c.ID)
			if ctx.Err() != nil {
				return // the caller left, which says nothing of the engine
			}
			a := killedAnswer{why: why, failed: err != nil, at: listed}
			if a.failed {
				a.at = now
			}
			c.Killed = why
			e.killedMu.Lock()
			defer e.killedMu.Unlock()
			if e.killed == nil {
				e.killed = map[string]killedAnswer{}
			}
			e.killed[c.ID] = a
		})
	}
	reads.Wait()
}

// whyKilled asks the engine. Podman says that someone stopped the container.
// Docker does not, but it starts one with these restart policies again after any
// end that nobody asked for, so one that stays down was stopped.
func (e *DockerEngine) whyKilled(ctx context.Context, id string) (string, error) {
	response, err := e.podmanGet(ctx, "containers/"+id+"/json")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	type ending struct {
		Status        string
		ExitCode      int
		OOMKilled     bool
		Error         string
		StoppedByUser bool
	}
	var body struct{ State *ending }
	switch response.StatusCode {
	case http.StatusOK:
		if err := json.NewDecoder(io.LimitReader(response.Body, 4<<20)).Decode(&body); err != nil {
			return "", err
		}
	case http.StatusNotFound: // Docker
		c, err := e.cli.ContainerInspect(ctx, id)
		if err != nil {
			return "", err
		}
		if c.ContainerJSONBase != nil && c.State != nil && c.HostConfig != nil {
			policy := c.HostConfig.RestartPolicy
			body.State = &ending{c.State.Status, c.State.ExitCode, c.State.OOMKilled, c.State.Error, policy.IsAlways() || policy.IsUnlessStopped()}
		}
	}
	switch end := body.State; {
	case end == nil:
		return "", errors.New("the engine did not say")
	case end.Status != "exited" && end.Status != "stopped" || end.ExitCode != killedCode:
		return "", nil // it has run since it was listed
	case end.OOMKilled:
		return KilledByMemory, nil
	case end.Error == "" && end.StoppedByUser:
		return KilledByStop, nil
	}
	return "", nil
}

// podmanGet reads from Podman's own API, under /libpod, which Docker answers
// with 404.
func (e *DockerEngine) podmanGet(ctx context.Context, path string) (*http.Response, error) {
	dial := e.cli.Dialer()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }, DisableKeepAlives: true}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://podman/v4.0.0/libpod/"+path, nil)
	if err != nil {
		return nil, err
	}
	return (&http.Client{Transport: transport}).Do(request)
}
