// Package targetregistry stores operator-confirmed target pins. It does not connect
// to hosts or establish that observations supplied by a caller are authentic.
package targetregistry

import (
	"bytes"
	"context"
	"sync"
	"time"

	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"github.com/umayr/brine/internal/agentclient"

	"golang.org/x/sys/unix"
)

var (
	ErrNotFound    = errors.New("target not found")
	ErrConflict    = errors.New("target already exists or changed")
	ErrUnconfirmed = errors.New("operator confirmation required")
	ErrMismatch    = errors.New("target identity unavailable or mismatched")
	ErrCleanup     = errors.New("registry lock cleanup failed")
	token          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

// PairingSecret redacts ordinary formatting. Its JSON encoding is still a
// secret, intended only for the private registry file.
type PairingSecret string

func (PairingSecret) String() string   { return "[HTTPS pairing redacted]" }
func (PairingSecret) GoString() string { return "[HTTPS pairing redacted]" }

// Record is private registry data. HTTPSPairing contains a bearer credential;
// never render, log, or expose whole records. Only HTTPS records are supported.
type Record struct {
	HTTPSAddress string        `json:"https_address,omitempty"`
	HTTPSPairing PairingSecret `json:"https_pairing,omitempty"`
	ID           string        `json:"id"`
	Revision     uint64        `json:"revision"`
}

// LegacyTarget is a read-only view of a registry entry written by a Brine
// release that supported SSH targets. Such entries are preserved verbatim in
// the registry file but are never usable as targets.
type LegacyTarget struct {
	ID   string
	Host string
	Port uint16
	raw  json.RawMessage
}

func (r Record) Validate() error {
	_, pairErr := agentclient.ParsePairing([]byte(r.HTTPSPairing))
	if !agentclient.ValidHTTPSAddress(r.HTTPSAddress) || pairErr != nil || r.Revision != 1 || !token.MatchString(r.ID) {
		return errors.New("invalid target record")
	}
	return nil
}

type disk struct {
	Version             int
	EventHead           string
	Targets             []Record       // HTTPS targets only
	Legacy              []LegacyTarget // old SSH entries, preserved verbatim
	HistoryIncarnations map[string]string
	order               []string // entry IDs in file order; entries not listed follow
}

type wireDisk struct {
	Version             int               `json:"version"`
	EventHead           string            `json:"event_head,omitempty"`
	Targets             []json.RawMessage `json:"targets"`
	HistoryIncarnations map[string]string `json:"history_incarnations,omitempty"`
}

// wireRecord is the on-disk shape of an HTTPS entry. Releases that supported SSH
// targets wrote every SSH-era field even for HTTPS entries, as zero values. This
// shape is read from and written to the file unchanged, so a registry stays
// loadable by the previous release (rollback). On load every SSH-era field must
// be zero or empty; a nonzero one fails closed.
type wireRecord struct {
	HTTPSAddress         string        `json:"https_address,omitempty"`
	HTTPSPairing         PairingSecret `json:"https_pairing,omitempty"`
	ID                   string        `json:"id"`
	Revision             uint64        `json:"revision"`
	Host                 string        `json:"host"`
	Port                 uint16        `json:"port"`
	User                 string        `json:"user"`
	KeyPath              string        `json:"key_path"`
	HostPublicKey        string        `json:"host_public_key"`
	HostKeySHA256        string        `json:"host_key_sha256"`
	AgentInstallationID  string        `json:"agent_installation_id"`
	EngineID             string        `json:"engine_id"`
	RemoteSocket         string        `json:"remote_socket"`
	AgentPublicKey       string        `json:"agent_public_key"`
	AgentFingerprint     string        `json:"agent_fingerprint"`
	EngineKind           string        `json:"engine_kind"`
	EngineSocket         string        `json:"engine_socket"`
	DaemonID             string        `json:"daemon_id"`
	Generation           uint64        `json:"generation"`
	RevealKeyFingerprint string        `json:"reveal_key_fingerprint"`
}

func (w wireRecord) record() (Record, bool) {
	rec := Record{HTTPSAddress: w.HTTPSAddress, HTTPSPairing: w.HTTPSPairing, ID: w.ID, Revision: w.Revision}
	rest := w
	rest.HTTPSAddress, rest.HTTPSPairing, rest.ID, rest.Revision = "", "", "", 0
	return rec, rest == wireRecord{}
}

func wireOf(r Record) wireRecord {
	return wireRecord{HTTPSAddress: r.HTTPSAddress, HTTPSPairing: r.HTTPSPairing, ID: r.ID, Revision: r.Revision}
}

// legacyKeys is the full key set every SSH-era entry carried.
var legacyKeys = []string{"id", "revision", "host", "port", "user", "key_path", "host_public_key", "host_key_sha256", "agent_installation_id", "engine_id", "remote_socket", "agent_public_key", "agent_fingerprint", "engine_kind", "engine_socket", "daemon_id", "generation", "reveal_key_fingerprint"}

// marshal writes entries in file order: legacy entries unchanged, HTTPS entries
// in the shape described on wireRecord. Entries not seen on load come last.
func (d disk) marshal() ([]byte, error) {
	w := wireDisk{Version: d.Version, EventHead: d.EventHead, Targets: []json.RawMessage{}, HistoryIncarnations: d.HistoryIncarnations}
	https := map[string]Record{}
	for _, t := range d.Targets {
		https[t.ID] = t
	}
	legacy := map[string]LegacyTarget{}
	for _, l := range d.Legacy {
		legacy[l.ID] = l
	}
	done := map[string]bool{}
	emit := func(id string) error {
		if done[id] {
			return nil
		}
		done[id] = true
		if t, ok := https[id]; ok {
			b, err := json.Marshal(wireOf(t))
			if err != nil {
				return err
			}
			w.Targets = append(w.Targets, b)
		} else if l, ok := legacy[id]; ok {
			w.Targets = append(w.Targets, l.raw)
		}
		return nil
	}
	for _, id := range d.order {
		if err := emit(id); err != nil {
			return nil, err
		}
	}
	for _, l := range d.Legacy {
		if err := emit(l.ID); err != nil {
			return nil, err
		}
	}
	for _, t := range d.Targets {
		if err := emit(t.ID); err != nil {
			return nil, err
		}
	}
	return json.MarshalIndent(w, "", "  ")
}

func (d disk) hasID(id string) bool {
	for _, t := range d.Targets {
		if t.ID == id {
			return true
		}
	}
	for _, t := range d.Legacy {
		if t.ID == id {
			return true
		}
	}
	return false
}

// Registry uses an operator-chosen private directory. All cooperating processes
// must use this API and the same canonical directory.
type Registry struct {
	dir            string
	observerMu     sync.RWMutex
	commitObserver CommitObserver
	syncDirectory  func() error // test-only sync fault injection
	strict         bool
	lockIdentity   os.FileInfo
	beforePublish  func()               // test-only synchronization hook
	closeFile      func(*os.File) error // test-only fault injection
	onLockWait     func()               // test-only lock contention signal
}

func Open(dir string) (*Registry, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("registry directory must be absolute and clean")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || st.Mode().Perm()&0077 != 0 {
		return nil, errors.New("registry directory must be private")
	}
	return &Registry{dir: dir}, nil
}

// ReadLease holds the shared kernel lock until Close. It must not be copied.
// Keep it open until all work using the returned record, including streams, ends.
type ReadLease struct {
	once      sync.Once
	file      *os.File
	closeFile func(*os.File) error
	err       error
}

// Close releases the lease. Concurrent and repeated calls are safe.
func (l *ReadLease) Close() error {
	l.once.Do(func() {
		closeFile := l.closeFile
		if closeFile == nil {
			closeFile = (*os.File).Close
		}
		if closeFile(l.file) != nil {
			l.err = ErrCleanup
		}
	})
	return l.err
}

func (r *Registry) closeLock(f *os.File) error {
	closeFile := r.closeFile
	if closeFile == nil {
		closeFile = (*os.File).Close
	}
	if closeFile(f) != nil {
		return ErrCleanup
	}
	return nil
}

func (r *Registry) lock(ctx context.Context, shared bool) (*os.File, error) {
	return r.lockFile(ctx, shared, !shared)
}

func (r *Registry) lockFile(ctx context.Context, shared, create bool) (*os.File, error) {
	if r.strict {
		create = false
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	flags := unix.O_RDWR | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Open(filepath.Join(r.dir, ".lock"), flags, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "lock")
	fail := func(err error) (*os.File, error) { return nil, errors.Join(err, r.closeLock(f)) }
	st, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || (r.strict && st.Size() != 0) {
		return fail(errors.New("invalid registry lock file"))
	}
	mode := unix.LOCK_EX
	if shared {
		mode = unix.LOCK_SH
	}
	for {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		err = unix.Flock(fd, mode|unix.LOCK_NB)
		if err == nil {
			if err := ctx.Err(); err != nil {
				return fail(err)
			}
			if r.strict {
				current, err := os.Lstat(filepath.Join(r.dir, ".lock"))
				if err != nil || !os.SameFile(st, current) || (r.lockIdentity != nil && !os.SameFile(r.lockIdentity, current)) {
					return fail(errors.New("registry lock missing or replaced"))
				}
				if err := r.checkMarker(); err != nil {
					return fail(err)
				}
			}
			return f, nil
		}
		if err == unix.EINTR {
			continue
		}
		if err != unix.EWOULDBLOCK && err != unix.EAGAIN {
			return fail(err)
		}
		if r.onLockWait != nil {
			r.onLockWait()
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return fail(ctx.Err())
		case <-timer.C:
		}
	}
}
func (r *Registry) lockedContext(ctx context.Context, fn func() error) (err error) {
	f, err := r.lock(ctx, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.closeLock(f)) }()
	return fn()
}

// AcquireRead returns an exact validated value and a shared-lock lease. The
// caller must close the lease only after the entire operation/stream completes.
// The lease protects against cooperating writers, not direct filesystem edits.
func (r *Registry) AcquireRead(ctx context.Context, id string) (Record, *ReadLease, error) {
	target, _, lease, err := r.acquireTarget(ctx, id)
	return target, lease, err
}

func (r *Registry) acquireTarget(ctx context.Context, id string) (Record, HistoryIncarnation, *ReadLease, error) {
	f, err := r.lock(ctx, true)
	if err != nil {
		return Record{}, HistoryIncarnation{}, nil, err
	}
	lease := &ReadLease{file: f, closeFile: r.closeFile}
	d, err := r.load()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return Record{}, HistoryIncarnation{}, nil, errors.Join(err, lease.Close())
	}
	for _, t := range d.Targets {
		if t.ID == id {
			incarnation, _ := parseHistoryIncarnation(d.HistoryIncarnations[id]) // nonempty entries have been checked by load
			return t, incarnation, lease, nil
		}
	}
	return Record{}, HistoryIncarnation{}, nil, errors.Join(ErrNotFound, lease.Close())
}
func (r *Registry) load() (disk, error) {
	d := disk{Version: 2, Targets: []Record{}}
	fd, err := unix.Open(filepath.Join(r.dir, "targets.json"), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) && !r.strict {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	f := os.NewFile(uintptr(fd), "targets")
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return d, err
	}
	if !st.Mode().IsRegular() || st.Size() > 4<<20 || st.Mode().Perm()&0077 != 0 {
		return d, errors.New("invalid registry file")
	}
	b, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil {
		return d, err
	}
	if len(b) > 4<<20 {
		return d, errors.New("registry too large")
	}
	// Reject duplicate JSON object keys as well as unknown fields and trailing values.
	if err = rejectDuplicateKeys(b); err != nil {
		return d, err
	}
	var w wireDisk
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err = dec.Decode(&w); err != nil {
		return d, err
	}
	if dec.Decode(new(any)) != io.EOF {
		return d, errors.New("trailing registry data")
	}
	if w.Version != 2 || w.Targets == nil || (w.EventHead != "" && !token.MatchString(w.EventHead)) {
		return d, errors.New("invalid registry version or targets")
	}
	canonical, err := json.MarshalIndent(w, "", "  ")
	if err != nil || !bytes.Equal(b, append(canonical, '\n')) {
		return d, errors.New("noncanonical registry JSON")
	}
	d = disk{Version: w.Version, EventHead: w.EventHead, Targets: []Record{}, HistoryIncarnations: w.HistoryIncarnations}
	seen := map[string]bool{}
	for _, raw := range w.Targets {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(raw, &keys); err != nil {
			return d, errors.New("invalid or duplicate target")
		}
		_, hasAddress := keys["https_address"]
		_, hasPairing := keys["https_pairing"]
		if hasAddress || hasPairing {
			var wr wireRecord
			td := json.NewDecoder(bytes.NewReader(raw))
			td.DisallowUnknownFields()
			t, zero := Record{}, false
			if td.Decode(&wr) == nil {
				t, zero = wr.record()
			}
			if !zero || t.Validate() != nil || seen[t.ID] {
				return d, errors.New("invalid or duplicate target")
			}
			// Either the shape written by earlier releases or the compact shape.
			compact := compactJSON(raw)
			old, e1 := json.Marshal(wr)
			cur, e2 := json.Marshal(t)
			if e1 != nil || e2 != nil || (!bytes.Equal(old, compact) && !bytes.Equal(cur, compact)) {
				return d, errors.New("noncanonical registry JSON")
			}
			seen[t.ID] = true
			d.Targets = append(d.Targets, t)
			d.order = append(d.order, t.ID)
			continue
		}
		// Entry written by an older release with SSH targets. It is kept
		// verbatim and never treated as a usable target. It must carry the
		// complete key set those releases wrote, with the right types.
		for _, k := range legacyKeys {
			if _, ok := keys[k]; !ok {
				return d, errors.New("invalid or duplicate target")
			}
		}
		var old struct {
			ID         string `json:"id"`
			Revision   uint64 `json:"revision"`
			Host       string `json:"host"`
			Port       uint16 `json:"port"`
			User       string `json:"user"`
			KeyPath    string `json:"key_path"`
			HostKey    string `json:"host_public_key"`
			HostSHA    string `json:"host_key_sha256"`
			InstallID  string `json:"agent_installation_id"`
			EngineID   string `json:"engine_id"`
			Remote     string `json:"remote_socket"`
			AgentKey   string `json:"agent_public_key"`
			AgentFP    string `json:"agent_fingerprint"`
			EngineKind string `json:"engine_kind"`
			EngineSock string `json:"engine_socket"`
			DaemonID   string `json:"daemon_id"`
			Generation uint64 `json:"generation"`
			RevealFP   string `json:"reveal_key_fingerprint"`
		}
		ld := json.NewDecoder(bytes.NewReader(raw))
		ld.DisallowUnknownFields()
		if ld.Decode(&old) != nil || !token.MatchString(old.ID) || old.Revision == 0 || old.Host == "" || old.Port == 0 || old.KeyPath == "" || seen[old.ID] {
			return d, errors.New("invalid or duplicate target")
		}
		seen[old.ID] = true
		d.Legacy = append(d.Legacy, LegacyTarget{ID: old.ID, Host: old.Host, Port: old.Port, raw: append(json.RawMessage(nil), raw...)})
		d.order = append(d.order, old.ID)
	}
	if err := d.validateHistoryIncarnations(); err != nil {
		return d, err
	}
	return d, nil
}
func compactJSON(raw []byte) []byte {
	var out bytes.Buffer
	if json.Compact(&out, raw) != nil {
		return nil
	}
	return out.Bytes()
}

// rejectDuplicateKeys also admits the field names of old SSH entries, which are
// preserved verbatim (see LegacyTarget).
func rejectDuplicateKeys(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	var walk func(string) error
	walk = func(kind string) error {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			if kind != "envelope" && kind != "record" && kind != "incarnations" {
				return errors.New("unexpected object")
			}
			seen := map[string]bool{}
			for dec.More() {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				s, ok := k.(string)
				allowed := kind == "envelope" && (s == "version" || s == "event_head" || s == "targets" || s == "history_incarnations") || kind == "incarnations" && token.MatchString(s) || kind == "record" && (s == "https_address" || s == "https_pairing" || s == "id" || s == "revision" || s == "host" || s == "port" || s == "user" || s == "key_path" || s == "host_public_key" || s == "host_key_sha256" || s == "agent_installation_id" || s == "engine_id" || s == "remote_socket" || s == "agent_public_key" || s == "agent_fingerprint" || s == "engine_kind" || s == "engine_socket" || s == "daemon_id" || s == "generation" || s == "reveal_key_fingerprint")
				if !ok || !allowed || seen[s] {
					return errors.New("noncanonical, unknown or duplicate JSON key")
				}
				seen[s] = true
				child := "scalar"
				if kind == "envelope" && s == "targets" {
					child = "targets"
				} else if kind == "envelope" && s == "history_incarnations" {
					child = "incarnations"
				}
				if err = walk(child); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		case '[':
			if kind != "targets" {
				return errors.New("unexpected array")
			}
			for dec.More() {
				if err := walk("record"); err != nil {
					return err
				}
			}
			_, err = dec.Token()
			return err
		}
		return errors.New("invalid JSON")
	}
	return walk("envelope")
}
func (r *Registry) save(ctx context.Context, d disk) (resultErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	receipt, observeErr := r.prepareCommit(ctx, &d)
	if observeErr != nil {
		return observeErr
	}
	defer func() { receipt.Done(resultErr) }()
	b, err := d.marshal()
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if len(b) > 4<<20 {
		return errors.New("registry too large")
	}
	f, err := os.CreateTemp(r.dir, ".targets-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if r.beforePublish != nil {
		r.beforePublish()
	}
	// Cancellation can race the OS rename. Once publication begins, an error
	// or cancellation may mean the value was installed; reconcile, never retry blindly.
	if err = ctx.Err(); err != nil {
		return err
	}
	if r.strict {
		if err := r.checkMarker(); err != nil {
			return err
		}
		if _, err := r.load(); err != nil {
			return err
		}
		st, err := os.Lstat(filepath.Join(r.dir, ".lock"))
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() != 0 || !os.SameFile(r.lockIdentity, st) {
			return errors.New("registry lock missing, invalid or replaced")
		}
	}
	if err = os.Rename(name, filepath.Join(r.dir, "targets.json")); err != nil {
		return err
	}
	if err := r.syncCommitDirectory(); err != nil {
		return err
	}
	// The rename may already have committed even if the context has expired.
	return ctx.Err()
}

// List fails closed if any record or the storage envelope is malformed.
func (r *Registry) List() ([]Record, error) { return r.ListContext(context.Background()) }

// ListContext loads a validated snapshot under a shared lock. Its context
// bounds lock acquisition, not filesystem I/O after acquisition.
func (r *Registry) ListContext(ctx context.Context) ([]Record, error) {
	f, err := r.lockFile(ctx, true, true)
	if err != nil {
		return nil, err
	}
	d, err := r.load()
	err = errors.Join(err, r.closeLock(f))
	if err != nil {
		return nil, err
	}
	return d.Targets, nil
}

// ListLegacy returns old SSH entries, which are read-only and unusable.
func (r *Registry) ListLegacy(ctx context.Context) ([]LegacyTarget, error) {
	f, err := r.lockFile(ctx, true, true)
	if err != nil {
		return nil, err
	}
	d, err := r.load()
	err = errors.Join(err, r.closeLock(f))
	if err != nil {
		return nil, err
	}
	return d.Legacy, nil
}
func (r *Registry) Get(id string) (Record, error) { return r.GetContext(context.Background(), id) }

// GetContext returns a validated snapshot, but does not pin it after return.
func (r *Registry) GetContext(ctx context.Context, id string) (Record, error) {
	ts, err := r.ListContext(ctx)
	if err != nil {
		return Record{}, err
	}
	for _, t := range ts {
		if t.ID == id {
			return t, nil
		}
	}
	return Record{}, ErrNotFound
}

// Add requires the exact reviewed record; duplicate IDs never overwrite.
func (r *Registry) Add(t Record, reviewed Record) error {
	return r.AddContext(context.Background(), t, reviewed)
}

// AddContext is Add with a cancellable lock wait.
func (r *Registry) AddContext(ctx context.Context, t Record, reviewed Record) error {
	if t != reviewed {
		return ErrUnconfirmed
	}
	if err := t.Validate(); err != nil {
		return err
	}
	if t.Revision != 1 {
		return ErrConflict
	}
	return r.lockedContext(ctx, func() error {
		d, e := r.load()
		if e != nil {
			return e
		}
		if d.hasID(t.ID) {
			return ErrConflict
		}
		if e := ctx.Err(); e != nil {
			return e
		}
		d.Targets = append(d.Targets, t)
		if err := d.assignHistoryIncarnation(t.ID); err != nil {
			return err
		}
		return r.save(ctx, d)
	})
}

// ForgetHTTPS removes a paired HTTPS target from Brine after any cooperating
// readers finish. It does not revoke the token on the host or delete a stack.
func (r *Registry) ForgetHTTPS(ctx context.Context, id string) error {
	if !token.MatchString(id) {
		return ErrNotFound
	}
	return r.lockedContext(ctx, func() error {
		d, err := r.load()
		if err != nil {
			return err
		}
		for i, target := range d.Targets {
			if target.ID == id {
				d.Targets = append(d.Targets[:i], d.Targets[i+1:]...)
				delete(d.HistoryIncarnations, id)
				return r.save(ctx, d)
			}
		}
		return ErrNotFound
	})
}
