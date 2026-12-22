//go:build linux || darwin

package hosthelper

import (
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"syscall"
	"time"
)

const (
	maxOutput  = 64 * 1024
	drainWait  = time.Second
	scriptPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// execute runs the script in its own process group and fills in the record:
// Succeeded, Failed, NotStarted if it never started, or else Running, which the
// caller reads as no result. ended reports that no process of the run is left,
// other than the services of a script that starts them.
func (s *Server) execute(j *job, c command, rec *record, lock *os.File) (ended bool) {
	req := rec.Request
	notStarted := func(detail string) bool {
		rec.State, rec.Detail = NotStarted, detail
		return true
	}
	select {
	case <-j.stop:
		return notStarted("cancelled before the script started")
	default:
	}
	if err := checkScript(c.Path, s.trust); err != nil {
		s.log.Printf("run %s: %v", req.RunID, err)
		return notStarted("the script failed the helper's safety check")
	}
	// Every process of the run inherits the write end, so its end of file says
	// that they are all gone, including ones that left the process group.
	alive, aliveChild, err := os.Pipe()
	if err != nil {
		return notStarted("the script could not be started")
	}
	defer alive.Close()
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir = "/"
	cmd.Env = []string{
		"PATH=" + scriptPath,
		"BRINE_RUN_ID=" + req.RunID,
		"BRINE_NAME=" + req.Name,
		"BRINE_OPERATION=" + req.Operation.String(),
		"BRINE_SNAPSHOT_ID=" + req.SnapshotID,
		"BRINE_STACK=" + req.Stack,
		"BRINE_SERVICE=" + req.Service,
	}
	// Output may hold secrets: it goes to the helper's log and nowhere else.
	out := &outputLog{log: s.log, runID: req.RunID, left: maxOutput}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = drainWait
	// Inherited as descriptors 10 and 11, out of a shell script's way. The lock
	// keeps this stack and service busy while the script outlives the helper.
	cmd.ExtraFiles = []*os.File{7: lock, 8: aliveChild}
	err = cmd.Start()
	aliveChild.Close()
	if err != nil {
		s.log.Printf("run %s: %v", req.RunID, err)
		return notStarted("the script could not be started")
	}
	kill := func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
	// Kept for a helper that does not live to see the script end.
	rec.PGID = cmd.Process.Pid
	if err := s.write(*rec); err != nil {
		s.log.Printf("run %s: cannot record the process group: %v", req.RunID, err)
	}
	var detail string
	select {
	case err = <-wait:
	case <-timer.C:
		detail = "timed out"
		kill()
		err = <-wait
	case <-j.stop:
		kill()
		err = <-wait
	}
	code := cmd.ProcessState.ExitCode()
	ended = drained(alive)
	// A leftover that closed the descriptors still shows in the process group.
	// The group ID stays reserved while it has members.
	grouped := syscall.Kill(-cmd.Process.Pid, 0) == nil
	// A service holds the descriptors from outside the group. That is expected
	// only when the script exited by itself, not when it was stopped.
	services := c.StartsServices && detail == "" && code >= 0
	held := errors.Is(err, exec.ErrWaitDelay)
	// Something kept the output from outside the group without the descriptors.
	rec.Escaped = held && ended && !grouped && !services
	switch {
	case grouped || !ended && !services:
		if detail == "" {
			detail = "the script left processes running"
		}
		kill()
		ended = drained(alive)
	default:
		ended = true
	}
	switch {
	case detail != "":
	case code < 0:
		detail = "the script was ended by a signal"
	case code > 0:
		rec.State, rec.ExitCode = Failed, code
	case held:
		detail = "the script left processes running"
	default:
		rec.State = Succeeded
	}
	rec.Detail = detail
	return ended
}

func drained(alive *os.File) bool {
	if alive.SetReadDeadline(time.Now().Add(drainWait)) != nil {
		return false
	}
	// A script that writes to the descriptor is read past.
	_, err := io.Copy(io.Discard, alive)
	return err == nil
}

// outputLog copies a bounded amount of script output to the log. exec calls it
// from one goroutine when it is both stdout and stderr.
type outputLog struct {
	log   *log.Logger
	runID string
	left  int
}

func (o *outputLog) Write(p []byte) (int, error) {
	if o.left > 0 {
		n := min(len(p), o.left)
		o.log.Printf("run %s output: %q", o.runID, p[:n])
		if o.left -= n; o.left == 0 {
			o.log.Printf("run %s output: the rest is dropped", o.runID)
		}
	}
	return len(p), nil
}
