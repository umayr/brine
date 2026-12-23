package api

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/hostengine"
	"github.com/umayr/brine/internal/hosts"
)

// hostReadTimeout bounds a read of a paired host, as on the pages.
const hostReadTimeout = 5 * time.Second

// pairedHosts lets the container and image routes act on a paired host, named
// by ?host=<id>. Without the parameter they act on Brine's own host and answer
// as they always have.
type pairedHosts struct {
	dir     hosts.Directory
	open    func(id string) engine.Engine
	timeout time.Duration
}

// EnableHosts is startup-only. It lets the owner name a paired host with
// ?host=<id> on the container and image routes.
func (s *Startup) EnableHosts(dir hosts.Directory) {
	p := &pairedHosts{dir: dir, open: func(id string) engine.Engine { return hostengine.New(dir, id) }, timeout: hostReadTimeout}
	s.ch.hosts, s.ih.hosts, s.sh.hostReads = p, p, p
}

// remote is a paired host a request names, with its engine.
type remote struct {
	host   hosts.Host
	engine engine.Engine
}

// pairedHost is the paired host a request names, or nil when it names none. ok
// is false when the request was answered: only the owner (browser session or
// owner API token) may name a host, and it must be one that is paired. Members
// and scoped keys are refused before this, by authentication; this is a second
// check.
func (p *pairedHosts) pairedHost(w http.ResponseWriter, r *http.Request) (_ *remote, ok bool) {
	q := r.URL.Query()
	if !q.Has("host") {
		return nil, true
	}
	w.Header().Set("Cache-Control", "no-store")
	if !auth.IsAccount(r) {
		writeError(w, http.StatusForbidden, "Only the owner can use paired hosts")
		return nil, false
	}
	if len(q["host"]) != 1 {
		writeError(w, http.StatusBadRequest, "Name one host")
		return nil, false
	}
	if p == nil {
		writeError(w, http.StatusNotFound, "Host not found")
		return nil, false
	}
	host, found := p.dir.Get(q.Get("host"))
	if !found {
		writeError(w, http.StatusNotFound, "Host not found")
		return nil, false
	}
	return &remote{host: host, engine: p.open(host.ID)}, true
}

// read runs one read of a paired host within the read deadline.
func (p *pairedHosts) read(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	err := fn(ctx)
	// The agent gets the same deadline and may see it pass first; its answer is
	// then that the engine was cut short, which is a timeout, not a down engine.
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) && !isTimeout(err) {
		err = errors.Join(ctx.Err(), err)
	}
	return err
}

func isTimeout(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || status.Code(err) == codes.DeadlineExceeded
}

// readFailure answers a failed read of a paired host. what is what could not be
// read, such as "the containers".
func (p *pairedHosts) readFailure(w http.ResponseWriter, rm *remote, what string, err error) {
	name := rm.host.Name
	switch {
	case rm.host.Refused != "":
		writeError(w, http.StatusServiceUnavailable, name+" was refused: "+rm.host.Refused+" "+what+" can't be read")
	case !rm.host.Connected:
		writeError(w, http.StatusServiceUnavailable, name+" is disconnected; "+what+" can't be read")
	case errors.Is(err, cerrdefs.ErrNotFound):
		writeError(w, http.StatusNotFound, "Not found on "+name)
	case isTimeout(err):
		writeError(w, http.StatusGatewayTimeout, name+" didn't answer in "+strconv.Itoa(int(p.timeout/time.Second))+" s")
	case agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable:
		writeError(w, http.StatusBadGateway, name+"'s container engine is not answering")
	default:
		writeError(w, http.StatusBadGateway, name+" could not read "+what)
	}
}

// changeRefused answers, and reports true, when Brine will not send a change to
// the host: what it last heard of the host's access says no or nothing, or the
// host is not connected. The agent's answer still decides when it is sent.
func changeRefused(w http.ResponseWriter, rm *remote) bool {
	name := rm.host.Name
	switch rm.host.Description.GetAccess() {
	case agentapi.Access_ACCESS_DEPLOY:
	case agentapi.Access_ACCESS_READ_ONLY:
		writeError(w, http.StatusForbidden, readOnlyText(name))
		return true
	default:
		writeError(w, http.StatusForbidden, name+"'s access is unknown; nothing was sent")
		return true
	}
	if !rm.host.Connected {
		writeError(w, http.StatusServiceUnavailable, name+" is disconnected; nothing was sent")
		return true
	}
	return false
}

func readOnlyText(name string) string {
	return name + "'s agent is read-only; nothing was sent. To allow changes, open Hosts → " + name + " → Edit and run the new command with deploy access"
}

const managedText = "Managed by Dill. Start and restart go through the agent only for a stack deployed to this host; otherwise only an emergency stop is sent"

// unknownResult is the answer to a change whose outcome Brine cannot place. It
// is never success and is never retried here.
func unknownResult(w http.ResponseWriter, rm *remote, what string) {
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "unknown", "error": "The " + what + " on " + rm.host.Name + " could not be confirmed; inspect it before retrying"})
}

// changeFailure answers a change the host did not make. A reason the agent gave
// says nothing was changed; anything else is unknown.
func changeFailure(w http.ResponseWriter, rm *remote, managed bool, verb, what string, err error) {
	name := rm.host.Name
	switch {
	case errors.Is(err, hostengine.ErrResultUnknown):
		unknownResult(w, rm, what)
	case errors.Is(err, cerrdefs.ErrPermissionDenied):
		writeError(w, http.StatusForbidden, readOnlyText(name))
	case errors.Is(err, cerrdefs.ErrNotImplemented):
		// The agent refuses Dill's containers and its own.
		if verb == "pull" || verb == "remove" {
			writeError(w, http.StatusConflict, name+" does not do that; nothing was changed")
		} else if managed || verb == "start" {
			writeError(w, http.StatusConflict, managedText)
		} else {
			writeError(w, http.StatusConflict, "This is the host's Brine agent; it can't stop or restart itself")
		}
	case errors.Is(err, cerrdefs.ErrNotFound):
		writeError(w, http.StatusNotFound, "Not found on "+name+"; nothing was changed")
	case errors.Is(err, cerrdefs.ErrConflict):
		writeError(w, http.StatusConflict, name+" is busy with it; nothing was changed")
	case errors.Is(err, cerrdefs.ErrUnavailable) && agentapi.ReasonOf(err) == agentapi.ReasonEngineUnavailable:
		writeError(w, http.StatusBadGateway, name+"'s container engine is not answering; nothing was changed")
	case errors.Is(err, cerrdefs.ErrUnavailable):
		writeError(w, http.StatusBadGateway, name+" could not be reached; nothing was sent")
	case errors.Is(err, cerrdefs.ErrInvalidArgument), errors.Is(err, cerrdefs.ErrResourceExhausted):
		writeError(w, http.StatusBadGateway, name+" refused the request; nothing was changed")
	default:
		unknownResult(w, rm, what)
	}
}

func (p *pairedHosts) listContainers(w http.ResponseWriter, r *http.Request, rm *remote) {
	var list []engine.ContainerInfo
	err := p.read(r.Context(), func(ctx context.Context) (err error) { list, err = rm.engine.ListContainers(ctx); return err })
	if err != nil {
		p.readFailure(w, rm, "the containers", err)
		return
	}
	writeJSON(w, http.StatusOK, shown(r, list))
}

func (p *pairedHosts) inspectContainer(w http.ResponseWriter, r *http.Request, rm *remote, id string) {
	var c *engine.ContainerInfo
	err := p.read(r.Context(), func(ctx context.Context) (err error) { c, err = rm.engine.InspectContainer(ctx, id); return err })
	if err != nil {
		p.readFailure(w, rm, "the container", err)
		return
	}
	writeJSON(w, http.StatusOK, shownOne(r, c))
}

func (p *pairedHosts) listImages(w http.ResponseWriter, r *http.Request, rm *remote) {
	var list []engine.ImageInfo
	err := p.read(r.Context(), func(ctx context.Context) (err error) { list, err = rm.engine.ListImages(ctx); return err })
	if err != nil {
		p.readFailure(w, rm, "the images", err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (p *pairedHosts) containerLogs(w http.ResponseWriter, r *http.Request, rm *remote, id string, follow bool, tail int) {
	if !rm.host.Connected {
		p.readFailure(w, rm, "the logs", nil)
		return
	}
	rc, err := rm.engine.ContainerLogs(r.Context(), id, follow, tail)
	switch {
	case err == nil:
	case errors.Is(err, cerrdefs.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, "tail must be a positive number of lines")
		return
	default:
		p.readFailure(w, rm, "the logs", err)
		return
	}
	defer rc.Close()
	streamLogs(w, rc, "Log stream from "+rm.host.Name+" incomplete; retry")
}

// changeContainer starts, stops or restarts a container on a paired host, by the
// same rules as the pages. A Dill-managed container gets only an emergency stop
// (?emergency=true), and the agent's answer decides, unless viaDill answers it
// through the reviewed path for its one service.
func (p *pairedHosts) changeContainer(w http.ResponseWriter, r *http.Request, rm *remote, ref, verb, done string, viaDill func(http.ResponseWriter, *http.Request, *remote, *engine.ContainerInfo, string, string) bool) {
	if changeRefused(w, rm) {
		return
	}
	var c *engine.ContainerInfo
	err := p.read(r.Context(), func(ctx context.Context) (err error) { c, err = rm.engine.InspectContainer(ctx, ref); return err })
	switch {
	case errors.Is(err, cerrdefs.ErrNotFound):
		writeError(w, http.StatusNotFound, "Not found on "+rm.host.Name+"; nothing was sent")
		return
	case err != nil:
		writeError(w, http.StatusBadGateway, rm.host.Name+" could not read the container; nothing was sent")
		return
	}
	managed := engine.DillAssociated(c)
	if verb == "stop" && r.URL.Query().Get("emergency") == "true" && !auth.OwnerAct(r.Context()) {
		writeError(w, http.StatusForbidden, "only an owner may make an emergency stop")
		return
	}
	if managed {
		if verb != "stop" || r.URL.Query().Get("emergency") != "true" {
			if viaDill != nil && viaDill(w, r, rm, c, verb, done) {
				return
			}
			writeError(w, http.StatusConflict, managedText)
			return
		}
		slog.Warn("emergency stop of Dill-managed container bypasses Dill", "host", rm.host.ID, "container", c.ID, "stack", c.Labels["dill.stack"], "service", c.Labels["dill.service"], "actor", auth.Identity(r))
	}
	var call func(context.Context, string) error
	switch verb {
	case "start":
		call = rm.engine.StartContainer
	case "stop":
		call = rm.engine.StopContainer
	default:
		call = rm.engine.RestartContainer
	}
	// The change has the lifecycle deadline, not the read one.
	if err := call(r.Context(), c.ID); err != nil {
		changeFailure(w, rm, managed, verb, "container "+verb, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": done})
}

// pullImage pulls an image on a paired host and streams its progress. Registry
// credentials, when given, go to that host's agent for this one pull only and are
// bound to the reference's registry (see pullCredentials). A pull whose progress
// breaks off has an unknown result and is not retried.
func (p *pairedHosts) pullImage(w http.ResponseWriter, r *http.Request, rm *remote, ref string, creds *engine.RegistryPullCredentials) {
	if changeRefused(w, rm) {
		return
	}
	var rc io.ReadCloser
	var err error
	if creds == nil {
		rc, err = rm.engine.PullImage(r.Context(), ref)
	} else {
		puller, ok := rm.engine.(engine.RegistryCredentialPuller)
		if !ok {
			writeError(w, http.StatusConflict, rm.host.Name+" cannot take registry credentials; nothing was pulled")
			return
		}
		rc, err = puller.PullImageWithRegistryCredentials(r.Context(), ref, *creds)
	}
	if err != nil {
		switch {
		case errors.Is(err, hostengine.ErrResultUnknown):
			unknownResult(w, rm, "image pull")
		case errors.Is(err, cerrdefs.ErrInvalidArgument), errors.Is(err, cerrdefs.ErrNotFound):
			if creds != nil {
				writeError(w, http.StatusBadRequest, rm.host.Name+" refused those credentials or that image reference; nothing was pulled")
				return
			}
			writeError(w, http.StatusBadRequest, rm.host.Name+" refused that image reference; nothing was pulled")
		default:
			changeFailure(w, rm, false, "pull", "image pull", err)
		}
		return
	}
	defer rc.Close()
	streamPull(w, rc, "Image pull progress from "+rm.host.Name+" broke off; the result is unknown, so check its images before retrying.")
}

func (p *pairedHosts) removeImage(w http.ResponseWriter, r *http.Request, rm *remote, id string, force bool) {
	if changeRefused(w, rm) {
		return
	}
	switch err := rm.engine.RemoveImage(r.Context(), id, force); {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, cerrdefs.ErrConflict):
		why := engine.ImageInUse(r.Context(), rm.engine.ListContainers, id)
		if why == "" {
			why = "The image is in use or " + rm.host.Name + " is busy with it; nothing was removed"
		}
		writeError(w, http.StatusConflict, why)
	case errors.Is(err, cerrdefs.ErrInvalidArgument):
		writeError(w, http.StatusBadRequest, rm.host.Name+" refused the request; nothing was removed")
	default:
		changeFailure(w, rm, false, "remove", "image removal", err)
	}
}
