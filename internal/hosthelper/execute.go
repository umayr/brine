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

// execute runs the script in its own process group. ended reports that no
// process of the run is left, other than the services of a script that starts
// them. A statusRefused result means it never started.
func (s *Server) execute(j *job, c command, req Request, lock *os.File) (status Status, code int, detail string, ended bool) {
	select {
	case <-j.stop:
		return Unknown, 0, "cancelled before the script started", true
	default:
	}
	if err := checkScript(c.Path, s.trust); err != nil {
		s.log.Printf("run %s: %v", req.RunID, err)
		return statusRefused, 0, "the script failed the helper's safety check", true
	}
	// Every process of the run inherits the write end, so its end of file says
	// that they are all gone, including ones that left the process group.
	alive, aliveChild, err := os.Pipe()
	if err != nil {
		return statusRefused, 0, "the script could not be started", true
	}
	defer alive.Close()
	cmd := exec.Command(c.Path, c.Args...)
	cmd.Dir = "/"
	cmd.Env = []string{
		"PATH=" + scriptPath,
		"BRINE_RUN_ID=" + req.RunID,
		"BRINE_NAME=" + req.Name,
		"BRINE_OPERATION=" + string(req.Operation),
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
		return statusRefused, 0, "the script could not be started", true
	}
	kill := func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

	wait := make(chan error, 1)
	go func() { wait <- cmd.Wait() }()
	timer := time.NewTimer(c.timeout)
	defer timer.Stop()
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
	code = cmd.ProcessState.ExitCode()
	ended = drained(alive)
	// A leftover that closed the descriptors still shows in the process group.
	// The group ID stays reserved while it has members.
	grouped := syscall.Kill(-cmd.Process.Pid, 0) == nil
	// A service holds the descriptors from outside the group. That is expected
	// only when the script exited by itself, not when it was stopped.
	services := c.StartsServices && detail == "" && code >= 0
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
		return Unknown, 0, detail, ended
	case code < 0:
		return Unknown, 0, "the script was ended by a signal", ended
	case code > 0:
		return Failed, code, "", ended
	case errors.Is(err, exec.ErrWaitDelay):
		return Unknown, 0, "the script left processes running", ended
	}
	return Success, 0, "", ended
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
