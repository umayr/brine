package logger

import (
	"io"
	"os"
	"regexp"
	"strconv"
	"sync/atomic"

	charm "github.com/charmbracelet/log"
)

var l = charm.New(os.Stderr)

var (
	rVerboseFlag    = regexp.MustCompile(`^-v+$`)
	rVerboseNumFlag = regexp.MustCompile(`^-v=(\d+)$`)
)

// ParseVerbosity scans args for -v, -vv, -vvv, -vvvv, -v=N flags.
// It returns the total verbosity count and the remaining args with those flags removed.
func ParseVerbosity(args []string) (int, []string) {
	count := 0
	remaining := args[:0:0]
	for _, arg := range args {
		if rVerboseFlag.MatchString(arg) {
			count += len(arg) - 1 // subtract leading '-'
			continue
		}
		if m := rVerboseNumFlag.FindStringSubmatch(arg); m != nil {
			n, _ := strconv.Atoi(m[1])
			count += n
			continue
		}
		remaining = append(remaining, arg)
	}
	return count, remaining
}

// Init configures the global logger based on verbosity level:
//
//	0          → Warn   (silent stderr; user-facing output goes to stdout via fmt.Printf)
//	1 (-v)     → Debug
//	2 (-vv)    → Debug + caller
//	3+ (-vvv)  → Debug + caller + timestamps
func Init(verbosity int) {
	switch {
	case verbosity <= 0:
		l.SetLevel(charm.WarnLevel)
	case verbosity == 1:
		l.SetLevel(charm.DebugLevel)
	case verbosity == 2:
		l.SetLevel(charm.DebugLevel)
		l.SetReportCaller(true)
	default:
		l.SetLevel(charm.DebugLevel)
		l.SetReportCaller(true)
		l.SetReportTimestamp(true)
	}
}

// SetOutput redirects log lines; tests use it to assert what is never logged.
func SetOutput(w io.Writer) { l.SetOutput(w) }

var suppressed atomic.Int32

// Suppress nests diagnostic suppression for a single CLI invocation. Restore
// only after its synchronous work and worker goroutines have completed.
func Suppress() func() { suppressed.Add(1); return func() { suppressed.Add(-1) } }

// Debugging reports whether Debug lines are written, for one that costs
// something to make.
func Debugging() bool { return suppressed.Load() == 0 && l.GetLevel() <= charm.DebugLevel }

func Debug(msg string, args ...any) {
	if suppressed.Load() == 0 {
		l.Debug(msg, args...)
	}
}
func Info(msg string, args ...any) {
	if suppressed.Load() == 0 {
		l.Info(msg, args...)
	}
}
func Warn(msg string, args ...any) {
	if suppressed.Load() == 0 {
		l.Warn(msg, args...)
	}
}
func Error(msg string, args ...any) {
	if suppressed.Load() == 0 {
		l.Error(msg, args...)
	}
}
