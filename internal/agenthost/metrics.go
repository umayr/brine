package agenthost

import (
	"context"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

const (
	defaultMetricsInterval = 5 * time.Second
	minMetricsInterval     = 2 * time.Second
	maxMetricsInterval     = 5 * time.Minute
)

// hostSample is one reading of the host. The CPU figures are running totals;
// each stream works out its own share from the last one it sent.
type hostSample struct {
	at                   time.Time
	cpuBusy, cpuTotal    uint64
	hasCPU               bool
	memoryTotal, memFree *uint64
	loadPerCore          *float64
	disk                 *agentapi.DiskUsage
	engineID             *string
}

// metricsHub samples the host while any stream is open, once for all of them.
// Each stream has its own schedule, kept from when it joined: a reading taken
// for another stream is sent to it only when its own is due, so a viewer that
// comes and goes never moves or delays the samples of a stream already open.
type metricsHub struct {
	mu      sync.Mutex
	streams map[chan hostSample]*metricsSub
	wake    chan struct{}
	stop    context.CancelFunc

	// Set by tests; zero values mean the real host.
	procRoot    string
	cgroupRoot  string
	diskPath    func(dataRoot string) string
	minInterval time.Duration
}

// metricsSub is one stream's schedule: its interval and when its next reading
// is due.
type metricsSub struct {
	interval time.Duration
	due      time.Time
}

// dueSoon is how early a reading may come for a stream, as a share of its
// interval (1/20), so that it is not put off a whole interval for a few
// milliseconds. It must stay well inside StreamHostMetrics's drop filter
// (tooSoon, below 9/10 of the interval): a reading the hub sends early that
// the stream then drops waits a whole interval more, which is the gap this
// schedule exists to prevent. TestDueSoonStaysInsideTheDropFilter checks it.
const dueSoon = 20

// tooSoon reports whether a reading gap after the last one sent is too short
// for a stream with interval: another stream may sample more often.
func tooSoon(gap, interval time.Duration) bool { return gap < interval*9/10 }

func (h *metricsHub) join(interval time.Duration, read func(context.Context) hostSample) (<-chan hostSample, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	samples := make(chan hostSample, 1)
	if h.streams == nil {
		h.streams = map[chan hostSample]*metricsSub{}
	}
	h.streams[samples] = &metricsSub{interval: interval, due: time.Now()}
	if h.stop == nil {
		ctx, stop := context.WithCancel(context.Background())
		h.stop, h.wake = stop, make(chan struct{}, 1)
		go h.run(ctx, h.wake, read) // which begins with a reading
		return samples, h.leave(samples)
	}
	// A new stream gets a reading at once.
	select {
	case h.wake <- struct{}{}:
	default:
	}
	return samples, h.leave(samples)
}

// leave is what a stream calls when it ends. The last one stops the hub.
func (h *metricsHub) leave(samples chan hostSample) func() {
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.streams, samples)
		if len(h.streams) == 0 {
			h.stop()
			h.stop = nil
		}
	}
}

func (h *metricsHub) run(ctx context.Context, wake <-chan struct{}, read func(context.Context) hostSample) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
		default:
		}
		sample := read(ctx)
		h.mu.Lock()
		if ctx.Err() != nil {
			h.mu.Unlock()
			return
		}
		next := maxMetricsInterval
		for samples, sub := range h.streams {
			if !sub.due.After(sample.at.Add(sub.interval / dueSoon)) {
				// A slow stream keeps only the newest reading.
				select {
				case <-samples:
				default:
				}
				samples <- sample
				// The next one is due a whole interval after this one was, so
				// the stream keeps its phase. A reading that took longer than
				// an interval skips what it missed, counted from when the
				// reading ended, so the hub never reads back to back.
				sub.due = sub.due.Add(sub.interval)
				for ended := time.Now(); !sub.due.After(ended); {
					sub.due = sub.due.Add(sub.interval)
				}
			}
			next = min(next, max(time.Until(sub.due), 0))
		}
		h.mu.Unlock()
		timer := time.NewTimer(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (s *Service) StreamHostMetrics(request *agentapi.StreamHostMetricsRequest, stream grpc.ServerStreamingServer[agentapi.StreamHostMetricsResponse]) error {
	release, ok := s.metricStreams.take(maxMetricStreams)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, "too many metric streams are open")
	}
	defer release()
	floor := minMetricsInterval
	if s.metrics.minInterval > 0 {
		floor = s.metrics.minInterval
	}
	interval := time.Duration(request.GetIntervalSeconds()) * time.Second
	if interval == 0 {
		interval = defaultMetricsInterval
	}
	interval = min(max(interval, floor), maxMetricsInterval)
	samples, leave := s.metrics.join(interval, s.readHost)
	defer leave()
	var last hostSample
	for {
		select {
		case <-stream.Context().Done():
			return stream.Context().Err()
		case sample := <-samples:
			// Another stream may sample more often than this one asked.
			if !last.at.IsZero() && tooSoon(sample.at.Sub(last.at), interval) {
				continue
			}
			out := &agentapi.StreamHostMetricsResponse{
				SampledAt: timestamppb.New(sample.at), MemoryTotalBytes: sample.memoryTotal, MemoryAvailableBytes: sample.memFree,
				LoadPerCore: sample.loadPerCore, EngineDisk: sample.disk, EngineId: sample.engineID,
			}
			if sample.hasCPU && last.hasCPU && sample.cpuTotal > last.cpuTotal && sample.cpuBusy >= last.cpuBusy {
				out.CpuUsedRatio = new(min(1, float64(sample.cpuBusy-last.cpuBusy)/float64(sample.cpuTotal-last.cpuTotal)))
			}
			if err := stream.Send(out); err != nil {
				return err
			}
			last = sample
		}
	}
}

// readHost reads /proc, which shows the host's CPU, memory and load from
// inside a container too.
func (s *Service) readHost(ctx context.Context) hostSample {
	root := s.metrics.procRoot
	if root == "" {
		root = "/proc"
	}
	sample := hostSample{at: time.Now()}
	cores := 0
	if data, err := os.ReadFile(root + "/stat"); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) == 0 || !strings.HasPrefix(fields[0], "cpu") {
				continue
			}
			if fields[0] != "cpu" {
				cores++
				continue
			}
			sample.cpuBusy, sample.cpuTotal, sample.hasCPU = cpuTimes(fields[1:])
		}
	}
	if data, err := os.ReadFile(root + "/meminfo"); err == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 3 || fields[2] != "kB" {
				continue
			}
			value, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				continue
			}
			value *= 1024
			switch fields[0] {
			case "MemTotal:":
				sample.memoryTotal = &value
			case "MemAvailable:":
				sample.memFree = &value
			}
		}
	}
	if data, err := os.ReadFile(root + "/loadavg"); err == nil && cores > 0 {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if load, err := strconv.ParseFloat(fields[0], 64); err == nil && load >= 0 {
				sample.loadPerCore = new(load / float64(cores))
			}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	dataRoot := ""
	// Each stream is due at its own moment; those close together share the
	// engine's answer.
	if details, err := s.hostDetails(engine.SharedRead(ctx)); err == nil {
		dataRoot = details.DataRoot
		if id, err := s.engineID(ctx, details); err == nil && id != "" {
			sample.engineID = &id
		}
	}
	path := s.metrics.diskPath
	if path == nil {
		path = host.EngineDiskPath
	}
	sample.disk = diskUsage(path(dataRoot))
	// Inside LXC, /proc can show the physical machine rather than the limits
	// the engine works within. Then none of its host figures are this host's.
	if !sameMemory(sample.memoryTotal, s.memoryTotal.Load()) {
		sample.hasCPU, sample.memoryTotal, sample.memFree, sample.loadPerCore = false, nil, nil, nil
		cgroups := s.metrics.cgroupRoot
		if cgroups == "" {
			cgroups = "/sys/fs/cgroup"
		}
		sample.readCgroup(root, cgroups, s.memoryTotal.Load(), s.cores.Load())
	}
	return sample
}

// readCgroup reads CPU and memory from the cgroup that holds everything of an
// LXC. The agent sees it only when it shares the engine's cgroup namespace
// (--cgroupns host): with one of its own, its path is "/" and the figures would
// be the agent's alone. The load is the physical machine's, whoever asks.
func (h *hostSample) readCgroup(proc, root string, memory, cores int64) {
	own, err := os.ReadFile(proc + "/self/cgroup")
	path, unified := strings.CutPrefix(strings.TrimSpace(string(own)), "0::/")
	if err != nil || !unified || path == "" || strings.HasPrefix(path, "..") || strings.Contains(path, "\n") || memory <= 0 || cores <= 0 {
		return
	}
	// The root of a real machine has no memory.current.
	used, ok := cgroupNumber(root+"/memory.current", "")
	if !ok {
		return
	}
	// What the kernel gives back when asked is available, as in /proc/meminfo.
	for _, name := range []string{"active_file", "inactive_file", "slab_reclaimable"} {
		cached, ok := cgroupNumber(root+"/memory.stat", name)
		if !ok {
			return
		}
		used -= min(used, cached)
	}
	total := uint64(memory)
	h.memoryTotal, h.memFree = &total, new(total-min(total, used))
	if busy, ok := cgroupNumber(root+"/cpu.stat", "usage_usec"); ok {
		h.cpuBusy, h.cpuTotal, h.hasCPU = busy, uint64(h.at.Sub(started).Microseconds()*cores), true
	}
}

// started is where the clock of a cgroup's CPU time begins; only differences count.
var started = time.Now()

// cgroupNumber reads the line of a cgroup file that begins with name, or the
// one number of a file without names.
func cgroupNumber(path, name string) (uint64, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if name != "" && len(fields) == 2 && fields[0] == name {
			fields = fields[1:]
		} else if name != "" || len(fields) != 1 {
			continue
		}
		value, err := strconv.ParseUint(fields[0], 10, 64)
		return value, err == nil
	}
	return 0, false
}

// sameMemory reports whether /proc and the engine see the same memory, to
// within 1%.
func sameMemory(proc *uint64, engine int64) bool {
	if proc == nil || engine <= 0 {
		return false
	}
	return math.Abs(float64(*proc)-float64(engine)) <= float64(engine)/100
}

// cpuTimes adds up a /proc/stat line. Idle and waiting for disk are not busy,
// and guest time is already part of user time.
func cpuTimes(fields []string) (busy, total uint64, ok bool) {
	if len(fields) < 5 {
		return 0, 0, false
	}
	for i, field := range fields[:min(len(fields), 8)] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return 0, 0, false
		}
		total += value
		if i != 3 && i != 4 {
			busy += value
		}
	}
	return busy, total, true
}

func diskUsage(path string) *agentapi.DiskUsage {
	var stat syscall.Statfs_t
	if path == "" || syscall.Statfs(path, &stat) != nil || stat.Blocks == 0 {
		return nil
	}
	size := uint64(stat.Bsize)
	return &agentapi.DiskUsage{TotalBytes: uint64(stat.Blocks) * size, AvailableBytes: uint64(stat.Bavail) * size}
}
