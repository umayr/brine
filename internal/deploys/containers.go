package deploys

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostdeploy"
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
			HoldsStorage: ct.GetHoldsStorage(), Killed: ct.GetKilled(), MemoryLimit: ct.MemoryLimit, NetworkOf: ct.GetNetworkOf(), CutOff: ct.GetCutOff(),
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
		code, ok := engine.ExitCode(c.Status)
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
// unhealthy, restarting, failed, killed, paused, stopped, completed, aside (kept
// by an update that did not end), waiting (for its storage), cutoff (from the
// network it shares) or unknown. code is
// set only when it exited and the engine said with what.
func ContainerClass(c engine.ContainerInfo) (class string, code *int) {
	switch {
	case engine.SetAside(c):
		return "aside", nil
	case c.WaitsForStorage:
		return "waiting", nil
	case c.CutOff != "":
		// However it ended, or running without any network.
		return "cutoff", nil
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
		code, ok := engine.ExitCode(c.Status)
		switch {
		case !ok:
			return "unknown", nil
		case code == 0 && c.Stack == "":
			// An unmanaged container that exited 0 may be a finished one-off job.
			return "completed", &code
		// 143 is a program that was told to stop. 137 is one that was killed,
		// which is also how the stop of one that ignores it ends.
		case code == 0, code == 143, code == 137 && c.Killed == engine.KilledByStop:
			return "stopped", &code
		case code == 137 && c.Killed != engine.KilledByMemory:
			return "killed", &code
		}
		return "failed", &code
	}
	return "unknown", nil
}

// classWords is the one word for each ContainerClass, as a line has it. A label
// is the same with a capital.
var classWords = map[string]string{
	"running": "running", "unhealthy": "unhealthy", "restarting": "restarting", "waiting": "waiting for storage",
	"cutoff": "no network",
	"failed": "crashed", "killed": "killed", "aside": "set aside", "paused": "paused",
	"stopped": "stopped", "completed": "stopped", "unknown": "unknown",
}

// ClassWord is the word every page says for a class of ContainerClass.
func ClassWord(class string) string { return classWords[class] }

// ContainerSays is the one rule of what a container says of its stack. The
// stack's row, its alert, the headline and the header's count all read it.
// wrong is what is wrong with it, or empty; for the state "unknown" it is that
// nothing is known.
func ContainerSays(c engine.ContainerInfo) (state, wrong string) {
	class, _ := ContainerClass(c)
	switch class {
	case "running":
		return "run", ""
	case "unhealthy", "restarting", "waiting", "cutoff":
		return "warn", ClassWord(class)
	case "aside":
		return "stop", ClassWord(class)
	case "stopped", "completed", "paused":
		return "stop", ""
	case "failed", "killed":
		return "err", ClassWord(class)
	}
	return "unknown", ClassWord("unknown")
}

// worstWords are the words an alert picks between for one service, worst first:
// what ended with an error, as a stack's row names it first, then what still
// runs badly. A word not listed is after these.
var worstWords = []string{ClassWord("failed"), ClassWord("killed"), ClassWord("restarting"), ClassWord("unhealthy")}

// WorseWord says whether the word a says more of a service than b does.
func WorseWord(a, b string) bool {
	rank := func(word string) int {
		if i := slices.Index(worstWords, word); i >= 0 {
			return i
		}
		return len(worstWords)
	}
	return rank(a) < rank(b)
}

// AppContainer is what a container of a stack says for the alert of a broken
// app, by ContainerSays, so that it and Needs attention never disagree. broken
// is the word for what is wrong, or empty. A job's container and one an update
// set aside say nothing: ok is false.
func AppContainer(c engine.ContainerInfo, stack string) (service, broken string, unknown, running, ok bool) {
	if ofJob(c) || engine.SetAside(c) {
		return "", "", false, false, false
	}
	state, broken := ContainerSays(c)
	if unknown = state == "unknown"; unknown {
		broken = ""
	}
	// A health check that has not answered yet says neither way.
	starting := c.HealthStatus != nil && *c.HealthStatus == "starting"
	return ServiceOf(c, stack), broken, unknown || broken == "" && starting, state == "run", true
}

func ofJob(c engine.ContainerInfo) bool {
	return c.Labels["dill.job"] != "" || c.Labels["dill.job-name"] != ""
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

// Waits names the services of a stack that wait for storage, and since when.
func (s *Service) Waits(st *store.Stack) ([]string, time.Time) {
	if s == nil || s.waits == nil {
		return nil, time.Time{}
	}
	return s.waits(st)
}

// Marked is a list with what only Brine knows of a stack's containers in it:
// which wait for storage, and which were killed by Brine's own stop.
func (s *Service) Marked(st *store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo {
	waits, _ := s.Waits(st)
	list = slices.Clone(list)
	stops := sync.OnceValue(func() Stops { return s.Stops(st) })
	for i := range list {
		c := &list[i]
		if c.Stack != st.Name {
			continue
		}
		if c.HoldsStorage && c.State != "running" && slices.Contains(waits, ServiceOf(*c, st.Name)) {
			c.WaitsForStorage = true
		}
		// One that was down before it was stopped is stopped like any other.
		if c.CutOff != "" && c.State != "running" && stops().StoppedService(ServiceOf(*c, st.Name)) {
			c.CutOff = ""
		}
		if class, _ := ContainerClass(*c); class == "killed" && !ofJob(*c) && stops().StoppedService(ServiceOf(*c, st.Name)) {
			c.Killed = engine.KilledByStop
		}
	}
	return list
}

// MarkedOn is Marked for every one of the stacks that is on the host whose
// containers these are.
func (s *Service) MarkedOn(host string, stacks []*store.Stack, list []engine.ContainerInfo) []engine.ContainerInfo {
	for _, st := range stacks {
		if cmp.Or(st.Host, hostdeploy.LocalHost) == cmp.Or(host, hostdeploy.LocalHost) {
			list = s.Marked(st, list)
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
	containers := s.Marked(st, ServiceContainers(st.Name, read[st.Name]))
	if len(containers) == 0 {
		return StackNoContainers, false
	}
	stopped, up, unread := 0, false, false
	for _, c := range containers {
		switch state, wrong := ContainerSays(c); {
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
