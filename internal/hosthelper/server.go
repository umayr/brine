//go:build linux || darwin

package hosthelper

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	maxConns   = 32
	maxRunning = 4
	// Records are never deleted by the helper: a forgotten run ID could run
	// again. When they are full, new runs are refused.
	maxRecords = 10000
	maxRecord  = 16 * 1024
	ioTimeout  = 5 * time.Second
	cancelWait = 10 * time.Second
)

type record struct {
	Request
	State    State  `json:"state"`
	ExitCode int    `json:"exit_code,omitempty"`
	Detail   string `json:"detail,omitempty"`
	PGID     int    `json:"pgid,omitempty"` // the script's process group
	// Escaped means a process was seen that neither the lock nor the group
	// follows, so Unknown can never become Stopped.
	Escaped  bool      `json:"escaped,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
}

func (r record) response() response {
	return response{State: r.State, RunID: r.RunID, ExitCode: r.ExitCode, Detail: r.Detail}
}

type job struct {
	req        Request
	stop, done chan struct{}
	reason     string // why stop was closed; guarded by Server.mu
	// Set before done is closed.
	result     response
	unrecorded bool
}

// Server is the helper. Open it, then Serve.
type Server struct {
	cfg        config
	trust      string
	log        *log.Logger
	uids       map[uint32]bool
	maxRunning int
	maxRecords int
	stateLock  *os.File
	listener   *net.UnixListener

	mu      sync.Mutex
	jobs    map[string]*job
	records int
	closing bool
	conns   sync.WaitGroup
}

// Open reads the configuration, checks it and every script, and listens. It
// fails rather than start with anything another user could change.
func Open(configPath string, logger *log.Logger) (*Server, error) {
	return open(configPath, "/", logger)
}

func open(configPath, trust string, logger *log.Logger) (_ *Server, err error) {
	cfg, err := loadConfig(configPath, trust)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, trust: trust, log: logger, maxRunning: maxRunning, maxRecords: maxRecords,
		jobs: map[string]*job{}, uids: map[uint32]bool{0: true, uint32(os.Geteuid()): true}}
	for _, uid := range cfg.AllowUIDs {
		s.uids[uid] = true
	}
	for _, dir := range []string{cfg.StateDir, s.runs(), s.locks()} {
		switch err := os.Mkdir(dir, 0o700); {
		case err == nil:
			// Syncing a record is not enough if its new folder can vanish.
			if err := syncDir(filepath.Dir(dir)); err != nil {
				return nil, err
			}
		case !errors.Is(err, fs.ErrExist):
			return nil, err
		}
		if err := checkPath(dir, trust, true); err != nil {
			return nil, fmt.Errorf("state_dir: %w", err)
		}
	}
	// One helper per state folder.
	if s.stateLock, err = lockFile(filepath.Join(cfg.StateDir, "helper.lock")); err != nil {
		return nil, fmt.Errorf("another helper uses %s: %w", cfg.StateDir, err)
	}
	defer func() {
		if err != nil {
			s.stateLock.Close()
		}
	}()
	if err := s.recover(); err != nil {
		return nil, err
	}
	if s.listener, err = s.listen(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Server) runs() string  { return filepath.Join(s.cfg.StateDir, "runs") }
func (s *Server) locks() string { return filepath.Join(s.cfg.StateDir, "locks") }

// recover counts the records and marks runs that a previous helper did not
// finish as unknown. A later Lookup or Cancel may prove that they stopped.
func (s *Server) recover() error {
	entries, err := os.ReadDir(s.runs())
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			os.Remove(filepath.Join(s.runs(), e.Name()))
			continue
		}
		s.records++
		rec, err := s.read(id)
		if err != nil {
			s.log.Printf("run %s: unreadable record, it stays unknown: %v", id, err)
			continue
		}
		if rec.State == Running {
			rec.State, rec.Detail = Unknown, "the helper stopped during this run"
			if err := s.write(rec); err != nil {
				return err
			}
			s.log.Printf("run %s: interrupted, unknown", id)
		}
	}
	return nil
}

func (s *Server) listen() (*net.UnixListener, error) {
	path := s.cfg.Socket
	if err := checkPath(filepath.Dir(path), s.trust, true); err != nil {
		return nil, fmt.Errorf("socket folder: %w", err)
	}
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		conn, err := net.Dial("unix", path)
		if err == nil {
			conn.Close()
			return nil, fmt.Errorf("%s is already in use", path)
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, fmt.Errorf("%s: cannot tell whether it is in use: %w", path, err)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	// The socket gets its mode as it is made, and Lchown follows no link: a
	// container that can write the folder cannot aim either at another file.
	mask := 0o177
	if s.cfg.SocketGID != nil {
		mask = 0o117
	}
	old := syscall.Umask(mask)
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if gid := s.cfg.SocketGID; gid != nil {
		if err := os.Lchown(path, -1, *gid); err != nil {
			l.Close()
			return nil, err
		}
	}
	return l, nil
}

// Serve answers requests until Close.
func (s *Server) Serve() error {
	slots := make(chan struct{}, maxConns)
	var delay time.Duration
	for {
		slots <- struct{}{}
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			if !passing(err) {
				return err
			}
			// Exiting would kill the running scripts. Wait, longer each time.
			<-slots
			delay = min(max(2*delay, 5*time.Millisecond), time.Second)
			s.log.Printf("accept: %v; trying again in %s", err, delay)
			time.Sleep(delay)
			continue
		}
		delay = 0
		s.mu.Lock()
		if s.closing {
			s.mu.Unlock()
			conn.Close()
			return nil
		}
		s.conns.Add(1)
		s.mu.Unlock()
		go func() {
			defer func() { conn.Close(); <-slots; s.conns.Done() }()
			s.handle(conn)
		}()
	}
}

// passing reports an accept error that goes away when the host has descriptors
// or memory again.
func passing(err error) bool {
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.ENOBUFS, syscall.ENOMEM, syscall.ECONNABORTED} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// Close stops listening and waits for running scripts. When ctx ends first it
// stops them, and they have no result.
func (s *Server) Close(ctx context.Context) {
	s.mu.Lock()
	s.closing = true
	s.listener.Close()
	s.mu.Unlock()
	done := make(chan struct{})
	go func() { s.conns.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		s.mu.Lock()
		for _, j := range s.jobs {
			j.cancel("the helper was stopped")
		}
		s.mu.Unlock()
		<-done
	}
	s.stateLock.Close()
}

// cancel is called with Server.mu held.
func (j *job) cancel(reason string) {
	if j.reason == "" {
		j.reason = reason
		close(j.stop)
	}
}

// handle serves one connection. A run does not depend on the connection: it
// finishes and is recorded whether or not anyone is left to hear the answer.
func (s *Server) handle(conn *net.UnixConn) {
	conn.SetDeadline(time.Now().Add(ioTimeout))
	// The request is read even from a refused peer, so that the answer arrives.
	m, err := readMessage(conn)
	uid, uidErr := peerUID(conn)
	var res response
	switch {
	case uidErr != nil || !s.uids[uid]:
		s.log.Printf("refused a connection from uid %d (%v)", uid, uidErr)
		res = refused("this user may not use the helper")
	case err != nil:
		res = refused(err.Error())
	case m.Action == actionCheck:
		res = s.check(m.Request)
	case m.Action == actionRun:
		res = s.run(m.Request)
	case m.Action == actionLookup:
		res = s.lookup(m.RunID)
	case m.Action == actionCancel:
		res = s.cancel(m.RunID)
	}
	data, err := json.Marshal(res)
	if err != nil {
		return
	}
	conn.SetDeadline(time.Now().Add(ioTimeout))
	conn.Write(append(data, '\n'))
}

func readMessage(r io.Reader) (message, error) {
	var m message
	line, err := bufio.NewReaderSize(r, maxMessage).ReadSlice('\n')
	if err != nil {
		return m, errors.New("request too large or incomplete")
	}
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return m, errors.New("malformed request")
	}
	return m, m.validate()
}

func refused(detail string) response { return response{State: stateRefused, Detail: detail} }

// allowed returns the command behind a name, if this stack may use it for the
// operation, or else why not. The answer to a client never tells which part
// failed or names a path.
func (s *Server) allowed(req Request) (command, string) {
	c, ok := s.cfg.Commands[req.Name]
	if !ok {
		return c, "the name is not listed"
	}
	return c, c.denial(req.Stack, req.Operation)
}

const notAllowed = "this name is not available to this stack and operation"

func (s *Server) check(req Request) response {
	c, why := s.allowed(req)
	if why != "" {
		s.log.Printf("check %s %s for %s: not allowed: %s", req.Operation, req.Name, req.Stack, why)
		return refused(notAllowed)
	}
	if err := checkScript(c.Path, s.trust); err != nil {
		s.log.Printf("check %s: %v", req.Name, err)
		return refused("the script failed the helper's safety check")
	}
	return response{State: stateAllowed}
}

func (s *Server) run(req Request) response {
	c, j, lock, res := s.admit(req)
	if j == nil {
		return res
	}
	s.log.Printf("run %s: request %s, %s %s for %s/%s, snapshot %s",
		req.RunID, req.RequestID, req.Operation, req.Name, req.Stack, req.Service, req.SnapshotID)
	rec := record{Request: req, State: Running, Started: time.Now().UTC()}
	ended := s.execute(j, c, &rec, lock)

	s.mu.Lock()
	defer s.mu.Unlock()
	rec.Finished = time.Now().UTC()
	if rec.State != NotStarted {
		if j.reason != "" {
			rec.State, rec.ExitCode, rec.Detail = Running, 0, j.reason
		}
		// Still running here means that there is no result.
		if rec.State == Running {
			rec.State = Unknown
			if ended && !rec.Escaped {
				rec.State = Stopped
			}
		}
	}
	if err := s.write(rec); err != nil {
		s.log.Printf("run %s: cannot record the result: %v", req.RunID, err)
		rec.State, rec.ExitCode, rec.Detail = Unknown, 0, "the result could not be recorded"
		j.unrecorded = true
	}
	j.result = rec.response()
	// Processes that could not be stopped keep the lock until they exit.
	if ended {
		syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	}
	lock.Close()
	delete(s.jobs, req.RunID)
	close(j.done)
	s.log.Printf("run %s: request %s, %s %s", req.RunID, req.RequestID, rec.State, rec.Detail)
	return j.result
}

// admit either registers a new run, with its record on disk and its stack and
// service locked, or returns the answer for a run that must not start. A new
// run that is turned down is recorded as not_started, so that it never runs.
func (s *Server) admit(req Request) (command, *job, *os.File, response) {
	s.mu.Lock()
	defer s.mu.Unlock()
	answer := func(res response) (command, *job, *os.File, response) {
		res.RunID = req.RunID
		if res.State == stateRefused {
			s.log.Printf("run %s: request %s, refused and not recorded: %s", req.RunID, req.RequestID, res.Detail)
		}
		return command{}, nil, nil, res
	}
	rec, err := s.read(req.RunID)
	switch {
	// A cancel that arrived before its run has no other field.
	case err == nil && rec.Request == (Request{RunID: req.RunID}):
		return answer(rec.response())
	case err == nil && rec.Request != req:
		return answer(refused("the run ID was already used with different fields"))
	case err == nil:
		return answer(s.current(rec).response())
	case !errors.Is(err, fs.ErrNotExist):
		return answer(response{State: Unknown, Detail: "the record of this run cannot be read"})
	case s.full():
		return answer(refused("the helper's run records are full"))
	}

	no := func(detail, why string) (command, *job, *os.File, response) {
		now := time.Now().UTC()
		rec := record{Request: req, State: NotStarted, Detail: detail, Started: now, Finished: now}
		if err := s.create(rec); err != nil {
			s.log.Printf("run %s: cannot write the record: %v", req.RunID, err)
			return answer(refused(detail))
		}
		s.log.Printf("run %s: request %s, not_started: %s", req.RunID, req.RequestID, why)
		return answer(rec.response())
	}
	c, why := s.allowed(req)
	switch {
	case s.closing:
		return no("the helper is stopping", "the helper is stopping")
	case why != "":
		return no(notAllowed, why)
	case len(s.jobs) >= s.maxRunning:
		return no("too many runs at once", "too many runs at once")
	}
	const busy = "another run for this stack and service is in progress"
	lock, err := s.lockTarget(req)
	if err != nil {
		return no(busy, busy)
	}
	if err := s.create(record{Request: req, State: Running, Started: time.Now().UTC()}); err != nil {
		s.log.Printf("run %s: cannot write the record: %v", req.RunID, err)
		lock.Close()
		return answer(refused("the run could not be recorded"))
	}
	j := &job{req: req, stop: make(chan struct{}), done: make(chan struct{})}
	s.jobs[req.RunID] = j
	return c, j, lock, response{}
}

// current brings a record that was read up to date, with Server.mu held. An
// unfinished run without a job is Unknown, and Unknown turns into Stopped, for
// good, once every process of the run is proven to have ended.
func (s *Server) current(rec record) record {
	if s.jobs[rec.RunID] != nil {
		rec.State = Running
		return rec
	}
	if rec.State == Running {
		rec.State = Unknown
	}
	if rec.State != Unknown || rec.Escaped || !s.gone(rec) {
		return rec
	}
	stopped := rec
	stopped.State = Stopped
	if err := s.write(stopped); err != nil {
		s.log.Printf("run %s: cannot record that it stopped: %v", rec.RunID, err)
		return rec
	}
	s.log.Printf("run %s: every process has ended, %s", rec.RunID, Stopped)
	return stopped
}

// gone proves that an earlier run left no process. Its processes hold the lock
// of its stack and service, and the script's process group catches those that
// closed the descriptor.
func (s *Server) gone(rec record) bool {
	// A reused group ID keeps the run Unknown, which is the safe way round.
	if rec.PGID > 0 && !errors.Is(syscall.Kill(-rec.PGID, 0), syscall.ESRCH) {
		return false
	}
	// A later run has the lock only because nothing earlier held it.
	for _, j := range s.jobs {
		if j.req.Stack == rec.Stack && j.req.Service == rec.Service {
			return true
		}
	}
	lock, err := s.lockTarget(rec.Request)
	if err != nil {
		return false
	}
	lock.Close()
	return true
}

func (s *Server) lookup(id string) response {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, err := s.read(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return response{State: stateNotFound, RunID: id}
	case err != nil:
		return response{State: Unknown, RunID: id, Detail: "the record of this run cannot be read"}
	}
	return s.current(rec).response()
}

func (s *Server) cancel(id string) response {
	unrecorded := response{State: stateError, RunID: id, Detail: "the cancel could not be recorded"}
	s.mu.Lock()
	if j := s.jobs[id]; j != nil {
		j.cancel("cancelled")
		s.mu.Unlock()
		s.log.Printf("run %s: cancel requested", id)
		select {
		case <-j.done:
			if j.unrecorded {
				return unrecorded
			}
			return j.result
		case <-time.After(cancelWait):
			return response{State: Running, RunID: id, Detail: "cancelled, but it has not ended"}
		}
	}
	defer s.mu.Unlock()
	rec, err := s.read(id)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		// The run request may still be on its way: record the cancel so that it
		// cannot start afterwards.
		if s.full() {
			s.log.Printf("run %s: cannot record the cancel: the run records are full", id)
			return unrecorded
		}
		now := time.Now().UTC()
		rec = record{Request: Request{RunID: id}, State: NotStarted, Detail: "cancelled before it arrived", Started: now, Finished: now}
		if err := s.create(rec); err != nil {
			s.log.Printf("run %s: cannot record the cancel: %v", id, err)
			return unrecorded
		}
		s.log.Printf("run %s: %s: cancelled before it arrived", id, NotStarted)
		return rec.response()
	case err != nil:
		return response{State: Unknown, RunID: id, Detail: "the record of this run cannot be read"}
	}
	return s.current(rec).response()
}

func (s *Server) lockTarget(req Request) (*os.File, error) {
	sum := sha256.Sum256([]byte(req.Stack + "\x00" + req.Service))
	return lockFile(filepath.Join(s.locks(), hex.EncodeToString(sum[:])))
}

func lockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (s *Server) recordPath(id string) string { return filepath.Join(s.runs(), id+".json") }

func (s *Server) read(id string) (record, error) { return readRecord(s.recordPath(id), id) }

// full reports whether there is no room for another record, with Server.mu
// held. It counts again before saying so, because prune removes records while
// the helper runs.
func (s *Server) full() bool {
	if s.records < s.maxRecords {
		return false
	}
	entries, err := os.ReadDir(s.runs())
	if err != nil {
		s.log.Printf("cannot count the run records: %v", err)
		return true
	}
	s.records = 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			s.records++
		}
	}
	return s.records >= s.maxRecords
}

func readRecord(path, id string) (record, error) {
	var rec record
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return rec, err
	}
	defer f.Close()
	if err := json.NewDecoder(io.LimitReader(f, maxRecord)).Decode(&rec); err != nil {
		return rec, err
	}
	if rec.RunID != id {
		return rec, errors.New("record belongs to another run")
	}
	return rec, nil
}

// write replaces a record durably: a crash leaves the old one or the new one.
func (s *Server) write(rec record) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(s.runs(), "tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), s.recordPath(rec.RunID)); err != nil {
		return err
	}
	return syncDir(s.runs())
}

// create writes the first record of a run ID, or leaves none.
func (s *Server) create(rec record) error {
	if err := s.write(rec); err != nil {
		os.Remove(s.recordPath(rec.RunID))
		return err
	}
	s.records++
	return nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
