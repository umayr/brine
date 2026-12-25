package deploys

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/store"
)

// What the containers on a host say of a stack.

// Containers reads the containers a host's engine has, by stack. An error
// means they were not read, which is not the same as having none.
func (s *Service) Containers(ctx context.Context, host string) (map[string][]engine.ContainerInfo, error) {
	c, err := s.Client(host)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	list, err := c.ListContainers(ctx, &agentapi.ListContainersRequest{})
	if err != nil {
		return nil, err
	}
	out := map[string][]engine.ContainerInfo{}
	for _, ct := range list.GetContainers() {
		if ct.GetStack() == "" {
			continue
		}
		info := engine.ContainerInfo{
			ID: ct.GetId(), Name: ct.GetName(), Image: ct.GetImage(), State: ct.GetState(), Status: ct.GetStatus(),
			Ports: ct.GetPorts(), Labels: ct.GetLabels(), Stack: ct.GetStack(),
			HealthStatus: ct.HealthStatus, HealthConfigured: ct.HealthConfigured, RestartCount: ct.RestartCount,
			HoldsStorage: ct.GetHoldsStorage(),
		}
		if ct.GetCreatedAt() != nil {
			info.Created = ct.GetCreatedAt().AsTime()
		}
		out[info.Stack] = append(out[info.Stack], info)
	}
	return out, nil
}

// ServiceContainers are a stack's containers in a stable order, by service and
// name. A job's container that ended well is not one of the stack's services.
func ServiceContainers(stack string, list []engine.ContainerInfo) []engine.ContainerInfo {
	out := slices.DeleteFunc(slices.Clone(list), func(c engine.ContainerInfo) bool {
		_, job := c.Labels["dill.job"]
		code, ok := exitCode(c.Status)
		return job && c.State == "exited" && ok && code == 0
	})
	slices.SortStableFunc(out, func(a, b engine.ContainerInfo) int {
		return cmp.Or(strings.Compare(ServiceOf(a, stack), ServiceOf(b, stack)), CompareNames(a.Name, b.Name))
	})
	return out
}

// CompareNames orders names as text, but a number at their end by its value, so
// that worker-2 comes before worker-10.
func CompareNames(a, b string) int {
	const digits = "0123456789"
	textA, textB := strings.TrimRight(a, digits), strings.TrimRight(b, digits)
	if textA == textB {
		x, y := strings.TrimLeft(a[len(textA):], "0"), strings.TrimLeft(b[len(textB):], "0")
		if c := cmp.Or(len(x)-len(y), strings.Compare(x, y)); c != 0 {
			return c
		}
	}
	return strings.Compare(a, b)
}

// ContainerClass is the one reading of a container's reported state: running,
// unhealthy, restarting, failed, paused, stopped, completed, aside (kept by an
// update that did not end), waiting (for its storage) or unknown. code is set
// only when it exited and the engine said with what.
func ContainerClass(c engine.ContainerInfo) (class string, code *int) {
	switch {
	case engine.SetAside(c):
		return "aside", nil
	case c.WaitsForStorage:
		return "waiting", nil
	}
	switch c.State {
	case "running":
		if c.HealthStatus != nil && *c.HealthStatus == "unhealthy" {
			return "unhealthy", nil
		}
		return "running", nil
	case "restarting", "paused":
		return c.State, nil
	case "dead":
		return "failed", nil
	case "created":
		return "stopped", nil
	case "exited":
		code, ok := exitCode(c.Status)
		switch {
		case !ok:
			return "unknown", nil
		case code != 0:
			return "failed", &code
		case c.Stack == "":
			// An unmanaged container that exited 0 may be a finished one-off job.
			return "completed", &code
		}
		return "stopped", &code
	}
	return "unknown", nil
}

// ContainerSays is the one rule of what a container says of its stack. The
// stack's row, its alert, the headline and the header's count all read it.
// wrong is what is wrong with it, or empty; for the state "unknown" it is that
// nothing is known. stopped is set when Brine's records say the stack was
// stopped.
func ContainerSays(c engine.ContainerInfo, stopped bool) (state, wrong string) {
	class, code := ContainerClass(c)
	switch class {
	case "running":
		return "run", ""
	case "unhealthy", "restarting":
		return "warn", class
	case "waiting":
		return "warn", "waiting for storage"
	case "aside":
		return "stop", "set aside"
	case "stopped", "completed", "paused":
		return "stop", ""
	case "failed":
		// 143 is a container told to stop. 137 is also what a killed process
		// leaves, so it means stopped only when Brine did the stopping.
		if code != nil && (*code == 143 || *code == 137 && stopped) {
			return "stop", ""
		}
		return "err", "crashed"
	}
	return "unknown", "not known"
}

// AppContainer is what a container of a stack says for the alert of a broken
// app, by ContainerSays, so that it and Needs attention never disagree. A job's
// container and one an update set aside say nothing: ok is false.
func AppContainer(c engine.ContainerInfo, stack string, stopped bool) (service string, broken, unknown, running, ok bool) {
	if c.Labels["dill.job"] != "" || c.Labels["dill.job-name"] != "" || engine.SetAside(c) {
		return "", false, false, false, false
	}
	state, wrong := ContainerSays(c, stopped)
	unknown = state == "unknown"
	// A health check that has not answered yet says neither way.
	starting := c.HealthStatus != nil && *c.HealthStatus == "starting"
	return ServiceOf(c, stack), wrong != "" && !unknown, unknown || wrong == "" && starting, state == "run", true
}

var replicaSuffix = regexp.MustCompile(`[-_]\d+$`)

// ServiceOf names the service a container belongs to: the dill.service label when
// the engine reported one, otherwise the container name without the stack prefix
// and a trailing replica number.
func ServiceOf(c engine.ContainerInfo, stack string) string {
	if s := c.Labels["dill.service"]; s != "" {
		return s
	}
	name := strings.TrimPrefix(c.Name, "/")
	if stack != "" {
		name = strings.TrimPrefix(name, stack+"-")
		name = strings.TrimPrefix(name, stack+"_")
	}
	if trimmed := replicaSuffix.ReplaceAllString(name, ""); trimmed != "" {
		name = trimmed
	}
	if name == "" {
		return c.Name
	}
	return name
}

var exitCodePattern = regexp.MustCompile(`\((-?\d+)\)`)

// exitCode reads the code from a Docker-style status such as "Exited (137) 3 minutes ago".
// It reports false when the text carries none, so a missing code is never read as 0.
func exitCode(status string) (int, bool) {
	m := exitCodePattern.FindStringSubmatch(status)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// Waits names the services of a stack that wait for storage, and since when.
func (s *Service) Waits(st *store.Stack) ([]string, time.Time) {
	if s == nil || s.waits == nil {
		return nil, time.Time{}
	}
	return s.waits(st)
}

// MarkWaiting marks the containers of a stack that wait for storage.
func (s *Service) MarkWaiting(st *store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo {
	waits, _ := s.Waits(st)
	if len(waits) == 0 {
		return list
	}
	list = slices.Clone(list)
	for i, c := range list {
		if c.Stack == st.Name && c.HoldsStorage && c.State != "running" && slices.Contains(waits, ServiceOf(c, st.Name)) {
			list[i].WaitsForStorage = true
		}
	}
	return list
}

// Why an update that nobody pressed on the stack's page, by a run, a rule, a
// schedule or a webhook, passes a stack over: it leaves a stopped one stopped.
const (
	StackStopped      = "stopped"
	StackNoContainers = "no_containers"
	// StackNotRead is neither stopped nor running, and nothing is sent.
	StackNotRead = "state_unknown"
)

// UpdateState reads a stack's containers from its host, now. why is empty for
// a stack that is to be updated, and crashed says that one of those has a
// container that ended with an error.
func (s *Service) UpdateState(ctx context.Context, st *store.Stack) (why string, crashed bool) {
	host, ok := s.Host(st)
	if !ok {
		return StackNotRead, false
	}
	read, err := s.Containers(ctx, host)
	if err != nil {
		return StackNotRead, false
	}
	containers := s.MarkWaiting(st, ServiceContainers(st.Name, read[st.Name]))
	if len(containers) == 0 {
		return StackNoContainers, false
	}
	stoppedByBrine := s.StoppedByBrine(st)
	stopped, up, unread := 0, false, false
	for _, c := range containers {
		switch state, wrong := ContainerSays(c, stoppedByBrine); {
		case state == "stop" && wrong == "":
			stopped++
		case state == "unknown":
			unread = true
		default:
			up = true
			crashed = crashed || state == "err"
		}
	}
	switch {
	case stopped == len(containers):
		return StackStopped, false
	case unread && !up:
		return StackNotRead, false
	}
	return "", crashed
}
