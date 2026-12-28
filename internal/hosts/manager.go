package hosts

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/ownerfile"
	"google.golang.org/grpc"
)

const (
	joinLifetime    = 15 * time.Minute
	maxPendingJoins = 32
	// Limits on connections that have not proved who they are. Agents behind
	// one proxy or router share an address, so that limit cannot be small.
	maxHandshakes        = 256
	maxAddressHandshakes = 64
	logRefusedEvery      = 10 * time.Second

	describeEvery   = 30 * time.Second
	describeTimeout = 10 * time.Second
	// recheckAfter is the first wait before a host that is not yet in use is
	// asked again; it doubles up to describeEvery.
	recheckAfter = 2 * time.Second
)

// InvalidJoinError means a [JoinRequest] cannot be used as it is. Its text can be
// shown to the owner.
type InvalidJoinError string

func (e InvalidJoinError) Error() string { return string(e) }

// savedHost is a paired host in hosts.json.
type savedHost struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Key      string    `json:"key"` // hex fingerprint of the agent's public key
	PairedAt time.Time `json:"paired_at"`
	// Join is the hash of the last join secret this host used. If Brine's
	// answer to it got lost, the agent sends it again.
	Join string `json:"join"`
}

type savedHosts struct {
	Version int         `json:"version"`
	Hosts   []savedHost `json:"hosts"`
}

type pendingJoin struct {
	name string
	// replace is JoinRequest.Replace.
	replace bool
	expires time.Time
}

// validID says whether id is a pairing ID: 16 lowercase hex digits, as admit
// makes them. Brine's own machine is "local" (hostdeploy.LocalHost) in records,
// metrics history and the pages, so no pairing may ever take that name.
func validID(id string) bool {
	raw, err := hex.DecodeString(id)
	return err == nil && len(raw) == 8 && id == strings.ToLower(id)
}

func (s savedHosts) valid() bool {
	if s.Version != 1 {
		return false
	}
	seen := map[string]bool{}
	for _, h := range s.Hosts {
		key, err := hex.DecodeString(h.Key)
		if err != nil || len(key) != len(agentlink.Fingerprint{}) || h.Key != strings.ToLower(h.Key) || !validID(h.ID) || h.ID == h.Key || seen[h.ID] || seen[h.Key] {
			return false
		}
		seen[h.ID], seen[h.Key] = true, true
	}
	return true
}

// session is one live connection.
type session struct {
	client *grpc.ClientConn
	// cleared is set once the host is known not to serve Brine's own engine.
	// Until then Client does not hand it out. Guarded by Manager.mu.
	cleared bool
}

// Manager keeps the paired hosts and their connections. It implements
// [Directory] and [Pairing], and serves [agentlink.Path].
type Manager struct {
	dir   string
	image string
	// networkRange is Options.NetworkRange.
	networkRange string
	identity     *agentlink.Identity
	logf         func(format string, args ...any)
	now          func() time.Time

	mu sync.Mutex
	// handshakes counts unproven connections by address.
	handshakes  map[string]int
	handshaking int
	refused     int // since the last log line about one
	refusedLog  time.Time

	saved  []savedHost
	status map[string]Host // by ID; the part of Host that is not saved
	live   map[string]*session
	// joins are keyed by the hash of their secret. They are not saved, so
	// restarting Brine cancels them.
	joins  map[[sha256.Size]byte]pendingJoin
	closed bool

	// own and version are Options.OwnEngine and Options.Version. With either,
	// a host is not used until its agent has described itself and passed.
	own     func(context.Context) (OwnEngine, error)
	version string

	upgrades map[string]*upgrade // by host
	// wake is sent when there may be an upgrade to start or to finish.
	wake chan struct{}
}

var (
	_ Directory = (*Manager)(nil)
	_ Pairing   = (*Manager)(nil)
)

// Options are what a Manager is made with besides its folder.
type Options struct {
	// Image is the Brine image that join commands run.
	Image string
	// NetworkRange is this Brine's --network-range, which join commands carry
	// when it is not the default.
	NetworkRange string
	// Version, when set, is this Brine's: an agent of another version is refused,
	// with a message naming both.
	Version string
	// OwnEngine, when set, describes the engine Brine's own agent serves: a host
	// on that engine is refused.
	OwnEngine func(context.Context) (OwnEngine, error)
	Logf      func(format string, args ...any)
}

// Open loads the paired hosts from dir, a private directory. It also holds the
// key that agents know Brine by: if that is lost, every host must be paired
// again.
func Open(dir string, o Options) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("hosts folder: %w", err)
	}
	m := &Manager{
		dir: dir, image: o.Image, networkRange: o.NetworkRange, version: o.Version, own: o.OwnEngine, logf: o.Logf, now: time.Now,
		handshakes: map[string]int{},
		status:     map[string]Host{},
		live:       map[string]*session{},
		joins:      map[[sha256.Size]byte]pendingJoin{},
		upgrades:   map[string]*upgrade{},
		wake:       make(chan struct{}, 1),
	}
	data, err := agentlink.ReadFile(m.path())
	isNew := errors.Is(err, fs.ErrNotExist)
	if err == nil {
		var saved savedHosts
		if err := json.Unmarshal(data, &saved); err != nil || !saved.valid() {
			return nil, fmt.Errorf("%s is damaged or from a newer Brine", m.path())
		}
		m.saved = saved.Hosts
	} else if !isNew {
		return nil, err
	}
	m.identity, err = agentlink.LoadIdentity(filepath.Join(dir, "brine.key"), isNew)
	if err != nil {
		return nil, err
	}
	if isNew {
		// From here on, a missing key means it was lost.
		if err := m.save(nil); err != nil {
			return nil, err
		}
	}
	return m, nil
}

// Close ends every connection and refuses new ones.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	live := m.live
	m.live = map[string]*session{}
	m.mu.Unlock()
	for _, s := range live {
		_ = s.client.Close()
	}
}

func (m *Manager) path() string { return filepath.Join(m.dir, "hosts.json") }

// save writes hosts and, only if that worked, starts using them.
func (m *Manager) save(hosts []savedHost) error {
	data, err := json.MarshalIndent(savedHosts{Version: 1, Hosts: hosts}, "", "  ")
	if err != nil {
		return err
	}
	if err := ownerfile.Replace(m.path(), data); err != nil {
		return fmt.Errorf("save hosts: %w", err)
	}
	m.saved = hosts
	return nil
}

func (m *Manager) host(saved savedHost) Host {
	host := m.status[saved.ID]
	host.ID, host.Name, host.PairedAt = saved.ID, saved.Name, saved.PairedAt
	s, connected := m.live[saved.ID]
	// The connection to a refused host is kept only to have it upgraded.
	host.Connected = connected && host.Refused == ""
	m.describeUpgrade(&host, connected)
	// A new connection is unused until its first check, while the last
	// description is still the earlier connection's.
	host.Checking = connected && m.unchecked(s) && host.Refused == ""
	return host
}

func (m *Manager) List() []Host {
	m.mu.Lock()
	defer m.mu.Unlock()
	hosts := make([]Host, 0, len(m.saved))
	for _, saved := range m.saved {
		hosts = append(hosts, m.host(saved))
	}
	slices.SortFunc(hosts, func(a, b Host) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	return hosts
}

func (m *Manager) Get(id string) (Host, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(id)
	if i < 0 {
		return Host{}, false
	}
	return m.host(m.saved[i]), true
}

func (m *Manager) index(id string) int {
	return slices.IndexFunc(m.saved, func(h savedHost) bool { return h.ID == id })
}

func (m *Manager) Client(id string) (agentapi.HostServiceClient, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.index(id) < 0 {
		return nil, ErrNotFound
	}
	if reason := m.status[id].Refused; reason != "" {
		return nil, &RefusedError{Reason: reason}
	}
	s, ok := m.live[id]
	if !ok {
		return nil, ErrNotConnected
	}
	if m.unchecked(s) {
		return nil, ErrChecking
	}
	return agentapi.NewHostServiceClient(s.client), nil
}

// unchecked reports whether s may not be used yet. m.mu is held.
func (m *Manager) unchecked(s *session) bool {
	return (m.own != nil || m.version != "") && !s.cleared
}

func (m *Manager) CreateJoin(_ context.Context, request JoinRequest) (Join, error) {
	name := strings.TrimSpace(request.Name)
	if !ValidName(name) {
		return Join{}, InvalidJoinError(NameRule)
	}
	secret := make([]byte, sha256.Size)
	_, _ = rand.Read(secret) // never fails
	key := m.identity.Fingerprint()
	code, err := agentlink.EncodeJoinCode(&agentapi.JoinCode{Url: request.BrineURL, BrineKey: key[:], Secret: secret, Access: request.Access})
	if err != nil {
		return Join{}, InvalidJoinError("Choose an access level, and an address for Brine like https://brine.example.com.")
	}
	command, err := joinCommand(request.Engine, request.Access, request.Rootless, request.Console, request.SelfUpgrade, m.image, code, request.Replace)
	if err != nil {
		return Join{}, err
	}
	command += m.rangeFlag()

	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for hash, join := range m.joins {
		if !now.Before(join.expires) {
			delete(m.joins, hash)
		}
	}
	if len(m.joins) >= maxPendingJoins {
		return Join{}, InvalidJoinError("Too many unused commands. Wait for one to expire.")
	}
	expires := now.Add(joinLifetime)
	m.joins[sha256.Sum256(secret)] = pendingJoin{name: name, replace: request.Replace, expires: expires}
	return Join{Command: command, CreatedAt: now, ExpiresAt: expires}, nil
}

// rangeFlag ends a join command with the network range for the agent, which
// needs none for the default.
func (m *Manager) rangeFlag() string {
	if m.networkRange == "" || m.networkRange == host.DefaultNetworkRange {
		return ""
	}
	return " --network-range " + m.networkRange
}

// joinCommand is what the owner runs on the host, or without a code, what gives a
// paired host another agent. The agent's folder has the
// same path inside and outside the container, so that the engine can find files
// the agent puts there. The image's health check is for the server.
//
// The code is set as an environment variable of the command, because any user
// of the host can read the arguments of a running program.
// stopTimeout, in seconds, is longer than the agent's default --shutdown-wait
// (3 minutes), so a stop lets running deploys finish instead of the engine
// killing the agent after its default 10 seconds and leaving them unknown.
const stopTimeout = "200"

// Rootless Podman runs as the user who runs the command: the shell fills in
// that user's id and home. The agent reaches the user's Podman socket, and
// keeps its folder in the home at the same path inside and out. Such an engine
// cannot run stacks with secret files, which Dill reports and Brine refuses.
func joinCommand(engine agentapi.EngineKind, access agentapi.Access, rootless, console, selfUpgrade bool, image, code string, replace bool) (string, error) {
	state := "/var/lib/brine-agent"
	var prepare, run, mount, flags string
	restart := "unless-stopped"
	if rootless && engine != agentapi.EngineKind_ENGINE_KIND_PODMAN {
		return "", InvalidJoinError("Rootless is offered for Podman only.")
	}
	if console && access != agentapi.Access_ACCESS_DEPLOY {
		return "", InvalidJoinError("A console needs deploy access.")
	}
	switch engine {
	case agentapi.EngineKind_ENGINE_KIND_DOCKER:
		run, mount = "docker run", "/var/run/docker.sock"
		if replace {
			prepare = "docker stop -t " + stopTimeout + " brine-agent && docker rm brine-agent && "
		}
	case agentapi.EngineKind_ENGINE_KIND_PODMAN:
		// Unlike Docker, Podman does not create a folder that it mounts.
		if replace {
			prepare = "podman stop -t " + stopTimeout + " --ignore brine-agent && podman rm -f --ignore brine-agent && "
		}
		run = "podman run --security-opt label=disable"
		// Before Podman 5.5, podman-restart starts only these after a reboot.
		restart = "always"
		// The folder, not the socket: a restarted podman.socket makes a new one.
		mount = "/run/podman"
		flags = " --engine podman"
		if rootless {
			state, mount = `"$HOME/brine-agent"`, `"/run/user/$(id -u)/podman"`
			flags += ` --engine-socket "/run/user/$(id -u)/podman/podman.sock" --state-dir ` + state
		}
		prepare += "mkdir -p " + state + " && "
	default:
		return "", InvalidJoinError("Choose Docker or Podman.")
	}
	if selfUpgrade || access == agentapi.Access_ACCESS_DEPLOY {
		flags += " --self-upgrade"
	}
	if console {
		flags += " --allow-console"
	}
	pass := ""
	if code != "" {
		run, pass = agentlink.JoinVariable+"="+code+" "+run, " -e "+agentlink.JoinVariable
	}
	return prepare + fmt.Sprintf("%s -d --name brine-agent --restart %s --stop-timeout %s --no-healthcheck%s -v %s -v %s --entrypoint brine %s agent%s",
		run, restart, stopTimeout, pass, sameInside(mount), sameInside(state), image, flags), nil
}

// sameInside mounts a host path at the same path in the container. A quoted
// path is left for the host's shell to fill in.
func sameInside(path string) string {
	if strings.HasPrefix(path, `"`) {
		inner := strings.Trim(path, `"`)
		return `"` + inner + ":" + inner + `"`
	}
	return path + ":" + path
}

func (m *Manager) Rename(_ context.Context, id, name string) error {
	if !ValidName(name) {
		return errors.New(NameRule)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	i := m.index(id)
	if i < 0 {
		return ErrNotFound
	}
	hosts := slices.Clone(m.saved)
	hosts[i].Name = name
	return m.save(hosts)
}

func (m *Manager) Revoke(_ context.Context, id string) error {
	m.mu.Lock()
	i := m.index(id)
	if i < 0 {
		m.mu.Unlock()
		return ErrNotFound
	}
	if err := m.save(slices.Delete(slices.Clone(m.saved), i, i+1)); err != nil {
		m.mu.Unlock()
		return err
	}
	s := m.live[id]
	delete(m.live, id)
	delete(m.status, id)
	delete(m.upgrades, id)
	m.mu.Unlock()
	if s != nil {
		_ = s.client.Close()
	}
	return nil
}

// admit decides whether the holder of key is a paired host, pairing it if its
// secret is good. A host that is already paired can use a new secret too, which
// is how its owner changes its name or access. A bad secret is refused even from
// a paired host, because the agent takes acceptance as a yes to the access that
// came with the secret.
func (m *Manager) admit(key agentlink.Fingerprint, secret []byte) (id string, ok bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return "", false, errors.New("Brine is stopping")
	}
	hexKey := hex.EncodeToString(key[:])
	i := slices.IndexFunc(m.saved, func(h savedHost) bool { return h.Key == hexKey })
	hash := sha256.Sum256(secret)
	join, invited := m.joins[hash]
	invited = invited && m.now().Before(join.expires)
	joinHash := hex.EncodeToString(hash[:])
	if !invited {
		if i < 0 || len(secret) != 0 && m.saved[i].Join != joinHash {
			return "", false, nil
		}
		return m.saved[i].ID, true, nil
	}
	hosts := slices.Clone(m.saved)
	// The command that changes a paired host leaves its name, which the owner
	// may have changed since it was made.
	rename := i < 0 || !join.replace
	if i < 0 {
		raw := make([]byte, 8)
		_, _ = rand.Read(raw)
		i = len(hosts)
		hosts = append(hosts, savedHost{ID: hex.EncodeToString(raw), Key: hexKey, PairedAt: m.now().UTC()})
	}
	if rename {
		hosts[i].Name = join.name
	}
	hosts[i].Join = joinHash
	if err := m.save(hosts); err != nil {
		return "", false, err // the secret still works for another try
	}
	delete(m.joins, hash)
	status := m.status[hosts[i].ID]
	status.JoinedAt = m.now()
	m.status[hosts[i].ID] = status
	return hosts[i].ID, true, nil
}

// ServeHTTP accepts a connection from an agent and holds it until it ends. The
// agent proves who it is inside the connection, so no session is needed here.
func (m *Manager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	address := r.RemoteAddr
	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}
	if !m.beginHandshake(address) {
		http.Error(w, "busy", http.StatusServiceUnavailable)
		return
	}
	id, s, done, err := func() (id string, s *session, done <-chan struct{}, err error) {
		defer func() { m.endHandshake(address, err) }() // after a panic too, or its place is lost
		return m.handshake(w, r, address)
	}()
	if err != nil {
		return
	}
	defer m.drop(id, s)
	m.follow(id, s, done)
}

func (m *Manager) beginHandshake(address string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	address = httpx.Network(address)
	if m.handshaking >= maxHandshakes || m.handshakes[address] >= maxAddressHandshakes {
		return false
	}
	m.handshaking++
	m.handshakes[address]++
	return true
}

// endHandshake also logs a failure, but not each one: anyone can cause them.
func (m *Manager) endHandshake(address string, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handshaking--
	network := httpx.Network(address)
	if m.handshakes[network]--; m.handshakes[network] == 0 {
		delete(m.handshakes, network)
	}
	if err == nil {
		return
	}
	m.refused++
	if now := m.now(); now.Sub(m.refusedLog) >= logRefusedEvery {
		m.logf("agent connections refused: %d; the last from %s: %v", m.refused, address, err)
		m.refused, m.refusedLog = 0, now
	}
}

func (m *Manager) handshake(w http.ResponseWriter, r *http.Request, address string) (string, *session, <-chan struct{}, error) {
	conn, err := agentlink.Upgrade(w, r)
	if err != nil {
		return "", nil, nil, err
	}
	var id string
	client, done, err := agentlink.Accept(r.Context(), conn, m.identity, func(key agentlink.Fingerprint, secret []byte) (ok bool, err error) {
		id, ok, err = m.admit(key, secret)
		return ok, err
	})
	if err != nil {
		return "", nil, nil, err
	}
	s := &session{client: client}
	if !m.attach(id, s, address) {
		_ = client.Close()
		return "", nil, nil, errors.New("host was removed while it connected")
	}
	return id, s, done, nil
}

// attach makes s the host's connection. It replaces an older one, because an
// agent that comes back after losing its network is the more recent truth.
func (m *Manager) attach(id string, s *session, address string) bool {
	m.mu.Lock()
	if m.closed || m.index(id) < 0 {
		m.mu.Unlock()
		return false
	}
	old := m.live[id]
	m.live[id] = s
	status := m.status[id]
	status.ConnectedAt = m.now()
	status.LastSeen = status.ConnectedAt
	// Two machines with a copy of the same key would take turns here.
	if old != nil && status.RemoteAddr != address {
		m.logf("host %s is now connected from %s, replacing its live connection from %s", id, address, status.RemoteAddr)
	}
	status.RemoteAddr = address
	m.status[id] = status
	m.mu.Unlock()
	if old != nil {
		_ = old.client.Close()
	}
	return true
}

func (m *Manager) drop(id string, s *session) {
	_ = s.client.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.live[id] != s {
		return
	}
	delete(m.live, id)
	status := m.status[id]
	status.ConnectedAt = time.Time{}
	m.status[id] = status
}

// recordOwn saves what a host described and what checking it against Brine's
// own engine found. It reports whether s is still the host's connection, and
// whether it was cleared and refused before.
func (m *Manager) recordOwn(id string, s *session, description *agentapi.DescribeResponse, verdict ownVerdict, why, note string) (current, wasCleared, wasRefused bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	current = m.live[id] == s
	wasCleared, wasRefused = s.cleared, m.status[id].Refused != ""
	if !current {
		return current, wasCleared, wasRefused
	}
	status := m.status[id]
	status.Description, status.DescribedAt = description, m.now()
	status.LastSeen = status.DescribedAt
	// A host already cleared stays in use when one check cannot decide: a
	// failed inspect does not take a working host away.
	status.Refused, status.RefusedNote, status.Upgrade = "", "", ""
	switch verdict {
	case ownOther:
		s.cleared = true
		m.upgraded(id)
	case ownSame, otherVersion:
		s.cleared = false
		status.Refused, status.RefusedNote = why, note
		if verdict == otherVersion {
			status.Upgrade = m.upgradeCommand(description)
		}
	}
	m.status[id] = status
	m.signal()
	return current, wasCleared, wasRefused
}

// checkOwn checks a described host against Brine's own engine.
func (m *Manager) checkOwn(service agentapi.HostServiceClient, description *agentapi.DescribeResponse) (ownVerdict, string) {
	if m.own == nil {
		return ownOther, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), describeTimeout)
	defer cancel()
	own, err := m.own(ctx)
	if err != nil {
		// Brine's own agent runs, so this is passing: the host is not used
		// until Brine can compare, and is asked again.
		return ownUndecided, undecidedOwn
	}
	return checkOwnEngine(ctx, own, description, func(ctx context.Context, id string) error {
		_, err := service.InspectContainer(ctx, &agentapi.InspectContainerRequest{Id: id})
		return err
	})
}

// follow asks the agent to describe itself now and then, until the connection
// ends. A host on Brine's own engine, or whose agent runs another version and
// cannot upgrade, is refused: following ends, and with it the connection.
func (m *Manager) follow(id string, s *session, done <-chan struct{}) {
	service := agentapi.NewHostServiceClient(s.client)
	recheck, inUse := recheckAfter, false
	for {
		ctx, cancel := context.WithTimeout(context.Background(), describeTimeout)
		description, err := service.Describe(ctx, &agentapi.DescribeRequest{})
		cancel()
		if err == nil {
			verdict := otherVersion
			why, note := refusedVersion(m.version, description.GetAgentVersion())
			if why == "" {
				note = "On the engine Brine itself uses"
				verdict, why = m.checkOwn(service, description)
			}
			current, wasCleared, wasRefused := m.recordOwn(id, s, description, verdict, why, note)
			inUse = inUse || wasCleared || verdict == ownOther
			switch {
			case !current:
			case verdict == ownSame || verdict == otherVersion:
				// Logged once, not on every reconnect while it stays refused.
				if !wasRefused {
					m.logf("host %s refused: %s", id, why)
				}
				// One that can upgrade keeps its connection, for that call, and is
				// asked again: it may give an upgrade up without leaving.
				if verdict == ownSame || !m.upgradable(description) {
					return
				}
			case verdict == ownOther && why != "" && !wasCleared:
				m.logf("host %s accepted: %s", id, why)
			}
		}
		// One slow or failed answer must not keep a host out of use for long.
		wait := describeEvery
		if !inUse {
			wait, recheck = recheck, min(2*recheck, describeEvery)
		}
		select {
		case <-done:
			return
		case <-time.After(wait):
		}
	}
}
