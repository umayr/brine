package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/umayr/brine/internal/engine"
)

// engineHelp is why this machine's engine cannot be reached, and what to do.
type engineHelp struct {
	// Engine is "Docker" or "Podman". Level is levelUnknown where it may work.
	Engine, Level string
	// Do is what to do, Lines what to copy for it, and Then what follows.
	Do, Lines, Then string
	// Tried is Brine's own attempt, or "". What an engine answers is never here.
	Tried string
}

// Text is the words of the notice.
func (e engineHelp) Text() string {
	if e.Level == levelUnknown {
		return e.Engine + " does not answer"
	}
	return e.Engine + " not reachable"
}

const engineDialTimeout = 2 * time.Second

// engineHelp asks why the engine's list could not be read, from its socket.
func (h *Handler) engineHelp(ctx context.Context) *engineHelp {
	socket, local := strings.CutPrefix(h.Agent.Dill().TargetIdentity().Socket, "unix://")
	var err error
	if local {
		ctx, cancel := context.WithTimeout(ctx, engineDialTimeout)
		defer cancel()
		var conn net.Conn
		if conn, err = new(net.Dialer).DialContext(ctx, "unix", socket); err == nil {
			conn.Close()
		}
	}
	help := engineHelpFor(h.Engine, socket, local, engine.InContainer(), err)
	return &help
}

// engineHelpFor tells the cases apart. dial is what opening the socket gave.
func engineHelpFor(kind, socket string, local, contained bool, dial error) engineHelp {
	help := engineHelp{Engine: "Docker", Level: levelWrong}
	if kind == "podman" {
		help.Engine = "Podman"
	}
	if dial != nil {
		help.Tried = dial.Error()
	}
	const again = "Then start Brine again."
	switch {
	case !local:
		help.Do = fmt.Sprintf("Check that %s runs, and the address in Brine's --engine-socket or DOCKER_HOST.", help.Engine)
	case errors.Is(dial, fs.ErrNotExist) && contained:
		help.Do = fmt.Sprintf("Give Brine %s's socket. Add this to the command that starts Brine's container:", help.Engine)
		help.Lines, help.Then = "-v "+socket+":"+socket, "In a Compose file it goes under volumes, without the -v. "+again
	case errors.Is(dial, fs.ErrNotExist):
		help.Do, help.Lines = fmt.Sprintf("Install %s on this machine, or start it:", help.Engine), startEngine(kind, socket)
	case errors.Is(dial, fs.ErrPermission) && contained:
		help.Do = fmt.Sprintf("Brine may not open %s's socket. Give its container the group that owns the socket. This prints the group's number on the machine:", help.Engine)
		help.Lines, help.Then = "stat -c %g "+socket, "Add --group-add with that number to the command that starts Brine's container, or put it under group_add in its Compose file. "+again
	case errors.Is(dial, fs.ErrPermission):
		help.Do = fmt.Sprintf("Brine may not open %s's socket. Put the user that runs Brine in the group that owns %s. %s", help.Engine, socket, again)
	case errors.Is(dial, syscall.ECONNREFUSED):
		help.Do, help.Lines = help.Engine+" is not running. Start it on this machine:", startEngine(kind, socket)
		if contained {
			help.Then = "If it runs, start Brine again: it still holds the socket from before."
		}
	case dial != nil:
		help.Level = levelUnknown
		help.Do = fmt.Sprintf("%s did not take the connection in time. Look at its log, or start it again.", help.Engine)
	default:
		help.Level = levelUnknown
		help.Do = fmt.Sprintf("Its socket opens, but %s gave no list of containers. Look at its log, or start it again.", help.Engine)
	}
	return help
}

// startEngine is the command that starts the engine of a socket.
func startEngine(kind, socket string) string {
	switch {
	case runtime.GOOS == "darwin" && kind == "podman":
		return "podman machine start"
	case runtime.GOOS == "darwin":
		return "open -a Docker"
	case kind != "podman":
		return "sudo systemctl start docker"
	case strings.HasPrefix(socket, "/run/user/"):
		return "systemctl --user start podman.socket"
	}
	return "sudo systemctl start podman.socket"
}
