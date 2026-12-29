package findings

import (
	"cmp"
	"fmt"
	"time"

	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosts"
)

const engineUnavailableWord = "Engine unavailable"

// HostNotConnectedWords is the words of a host whose agent has no connection.
const HostNotConnectedWords = "not connected"

// HostState is what the directory's knowledge of a paired host says of it.
type HostState struct {
	// Kind is empty for a host with nothing wrong.
	Kind Kind
	// Level is "ok", "wrong" or "unknown".
	Level, Words, Why string
	// NoEngine says why the agent has no engine to use, or is empty.
	NoEngine string
}

// HostSays is what is said of a paired host.
func HostSays(host hosts.Host) HostState {
	d := host.Description
	var out HostState
	if d != nil {
		switch e := d.GetEngine(); {
		case e.GetRefused() != "":
			out.NoEngine = e.GetRefused() + "."
		case e == nil:
			out.NoEngine = "The agent is connected but cannot reach its container engine."
		}
	}
	says := func(kind Kind, level, words, why string) HostState {
		out.Kind, out.Level, out.Words, out.Why = kind, level, words, why
		return out
	}
	switch {
	case host.Upgrading != "":
		return says(HostUpgrading, LevelUnknown, "upgrading", "Its apps keep running, and Brine reads nothing here until the new agent is back.")
	case host.Refused != "":
		kind, words := HostRefused, "refused"
		if host.UpgradeFailed != "" {
			kind, words = HostUpgradeFailed, "upgrade failed"
		}
		return says(kind, LevelWrong, words, host.Refused+" Brine does not read or deploy to this host.")
	case !host.Connected:
		why := "Brine has no connection to this host's agent, so its containers and images are not known."
		if host.LastSeen.IsZero() {
			why += " It was not seen since Brine started."
		}
		if d != nil {
			why += " Its details are what it last reported."
		}
		return says(HostNotConnected, LevelUnknown, HostNotConnectedWords, why)
	case d == nil:
		return says(HostNotUsed, LevelUnknown, "not used yet", "The agent is connected but has not described itself.")
	case host.Checking:
		return says(HostNotUsed, LevelUnknown, "not used yet", "Brine is checking whether this host's engine is the one it uses itself. It is not used until Brine can tell.")
	case out.NoEngine != "":
		return says(EngineUnavailable, LevelWrong, "engine unavailable", out.NoEngine)
	}
	return says("", "ok", "", "")
}

// engineless is a host whose agent describes itself with no engine Brine knows.
func engineless(host hosts.Host) bool {
	return host.Description != nil && host.Description.GetEngine().GetId() == ""
}

// usable is a host whose containers can be read.
func usable(host hosts.Host) bool {
	return host.Refused == "" && host.Connected && !engineless(host)
}

// hostFindings is one finding for each host that is refused, disconnected, or
// connected with no engine, and the container problems and full disks of the
// others, then this machine's full disk. It uses only what the directory knows
// and what was already read. A host whose containers were not read has none of
// theirs; NotJudged names it, and it is never said to be fine.
func (j *judging) hostFindings() []Finding {
	var out []Finding
	known := map[string]map[string]bool{}
	for _, s := range j.Stacks {
		if s.Host == "" {
			continue
		}
		if known[s.Host] == nil {
			known[s.Host] = map[string]bool{}
		}
		known[s.Host][j.at(s.Host, s.Name)] = true
	}
	for _, host := range j.Hosts {
		said := HostSays(host)
		f := Finding{Kind: said.Kind, Word: Capitalize(said.Words), Reason: said.Why, Since: host.LastSeen,
			Subject: Subject{Name: host.Name, Host: host.ID, HostName: host.Name}}
		switch {
		case host.Refused != "":
			f.Severity, f.Since = Err, time.Time{}
		case !host.Connected:
			f.Severity, f.SinceIs = Unknown, since(host.LastSeen, LastSeen)
		case engineless(host):
			f.Severity, f.SinceIs = Err, since(host.LastSeen, LastAnswered)
			if said.NoEngine == "" {
				f.Kind, f.Word, f.Reason = EngineUnavailable, engineUnavailableWord, "The agent is connected but its container engine is not answering."
			}
		default:
			read := j.HostContainers[host.ID]
			if read.Why != "" {
				out = append(out, containersNotRead(host.Name, host.ID, read))
				continue
			}
			if read.State == fleet.Known && j.StacksRead != Failed {
				out = append(out, j.containersOn(read.Containers, known[host.ID], containerPlace{ID: host.ID, Name: host.Name, Prefix: j.at(host.ID, "")})...)
			}
			out = append(out, j.diskFindings(host.ID, host.Name)...)
			continue
		}
		out = append(out, f)
	}
	return append(out, j.diskFindings(hostdeploy.LocalHost, j.Machine)...)
}

// readFailedReason says why a host's containers are not known, by the state
// of Brine's newest read of them.
var readFailedReason = map[fleet.Failure]string{
	fleet.TimedOut:   "Brine's last read of this host's containers timed out, so their problems are not known.",
	fleet.EngineDown: "The host's container engine did not answer Brine's last read, so its containers' problems are not known.",
	fleet.ReadFailed: "Brine's last read of this host's containers failed, so their problems are not known.",
}

// ReadFailedReason is why a host's containers are not known after read, which
// failed.
func ReadFailedReason(why fleet.Failure) string {
	return readFailedReason[cmp.Or(why, fleet.ReadFailed)]
}

// containersNotRead is the finding for a host whose containers are not known,
// as Brine's last read of them failed.
func containersNotRead(name, id string, read fleet.Reading) Finding {
	return Finding{Kind: ContainersNotRead, Severity: Unknown, Word: "Containers not read", Reason: ReadFailedReason(read.Why),
		Subject: Subject{Name: name, Host: id, HostName: name}, Since: read.FailedAt, SinceIs: since(read.FailedAt, Tried)}
}

// Disk is what an engine's disk was last read to have in use.
type Disk struct {
	Used float64 // a ratio
	At   time.Time
}

// Full is whether less than a tenth is left.
func (d Disk) Full() bool { return d.Used >= 0.9 }

// NearlyFull is whether a disk that was full is still to be taken as full. It is
// lower than Full, so that one at the edge does not change with each reading.
func (d Disk) NearlyFull() bool { return d.Used >= 0.88 }

// Words are a disk's use, such as "disk 93%".
func (d Disk) Words() string { return fmt.Sprintf("disk %.0f%%", d.Used*100) }

// DiskReason is what a full disk means.
const DiskReason = "The disk that holds the engine's images and volumes is nearly full."

func (j *judging) diskFindings(id, name string) []Finding {
	disk := j.Disks[id]
	if disk == nil || !disk.Full() {
		return nil
	}
	return []Finding{{Kind: DiskFull, Severity: Err, Word: Capitalize(disk.Words()), Reason: DiskReason,
		Subject: Subject{Name: name, Host: id, HostName: name}, Since: disk.At, SinceIs: since(disk.At, ReadAt)}}
}
