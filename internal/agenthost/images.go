package agenthost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/distribution/reference"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/engine"
)

var imageIDPattern = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)

func (s *Service) ListImages(ctx context.Context, _ *agentapi.ListImagesRequest) (*agentapi.ListImagesResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	observed := timestamppb.Now()
	images, err := s.Engine.ListImages(ctx)
	if err != nil {
		return nil, engineError(err)
	}
	out := &agentapi.ListImagesResponse{ObservedAt: observed}
	for _, image := range images {
		tags := slices.DeleteFunc(slices.Clone(image.Tags), func(tag string) bool { return tag == "<none>:<none>" })
		message := &agentapi.Image{Id: image.FullID, Tags: tags, SizeBytes: image.Size, Version: image.Version}
		if image.Created.Unix() > 0 {
			message.CreatedAt = timestamp(image.Created)
		}
		out.Images = append(out.Images, message)
	}
	return fit(out)
}

func (s *Service) PullImage(request *agentapi.PullImageRequest, stream grpc.ServerStreamingServer[agentapi.PullImageResponse]) error {
	ref := request.GetReference()
	if _, err := reference.ParseNormalizedNamed(ref); err != nil {
		return agentapi.NewError(agentapi.ReasonInvalidArgument, "not an image reference")
	}
	var credentials *engine.RegistryPullCredentials
	if c := request.GetCredentials(); c != nil {
		credentials = &engine.RegistryPullCredentials{Registry: c.GetRegistry(), Username: c.GetUsername(), Password: c.GetPassword(), Saved: c.GetSaved()}
		registry, full := s.loginReference(ref)
		if !engine.ValidRegistryPull(ref, *credentials) || (credentials.Saved && registry != credentials.Registry) {
			return agentapi.NewError(agentapi.ReasonInvalidArgument, "the credentials are not for this image's registry")
		}
		if credentials.Saved {
			ref = full
		}
	}
	platform := request.GetPlatform()
	puller, _ := s.Engine.(engine.PlatformPuller)
	if platform != "" {
		if !engine.ValidPlatform(platform) {
			return agentapi.NewError(agentapi.ReasonInvalidArgument, "not a platform")
		}
		if puller == nil || !engine.Offers[engine.PlatformPuller](s.Engine) {
			return agentapi.NewError(agentapi.ReasonUnsupported, "this engine cannot pull for a platform")
		}
	}
	release, ok := s.pulls.take(maxPulls)
	if !ok {
		return agentapi.NewError(agentapi.ReasonBusy, "too many pulls are running")
	}
	defer release()
	full, unchecked := s.leaveFree(stream.Context(), request.GetMinFreeDisk())
	if full != "" {
		return refusePull(stream, full)
	}
	// No image is removed while one is pulled, and a review made before this
	// pull no longer holds.
	s.imageUse.RLock()
	defer s.imageUse.RUnlock()
	s.imagesChanged()
	defer s.imagesChanged()
	ctx, cancel := context.WithCancel(stream.Context())
	defer cancel()
	// Tells a silent engine from a failed pull: with credentials, the pull's
	// own error says nothing.
	if _, err := s.identify(ctx); err != nil {
		return err
	}
	if credentials != nil && credentials.Saved && !request.GetCredentials().GetChecked() {
		err := host.CheckLogin(ctx, ref, host.Login{Registry: credentials.Registry, Username: credentials.Username, Password: credentials.Password})
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			record := EnginePullLoginRecord
			if err != host.ErrLoginRefused {
				record = pullErrorRecord(agentapi.PullNotSentText + err.Error())
			}
			return refusePull(stream, record)
		}
	}
	var progress io.ReadCloser
	var err error
	switch {
	case platform != "":
		progress, err = puller.PullImagePlatform(ctx, ref, platform, credentials)
	case credentials != nil:
		progress, err = s.Engine.PullImageWithRegistryCredentials(ctx, ref, *credentials)
	default:
		progress, err = s.Engine.PullImage(ctx, ref)
	}
	if err != nil {
		login := errors.Is(err, engine.ErrPullLogin) || engine.PullNeedsLogin(err)
		if login || engine.PullRefused(err) {
			// The engine answered and said no, for a refused login for one. Say
			// so with a fixed record and no text of its own.
			if login {
				return refusePull(stream, EnginePullLoginRecord)
			}
			return refusePull(stream, EnginePullErrorRecord)
		}
		return pullError(err)
	}
	defer progress.Close()
	if err := stream.SendHeader(nil); err != nil {
		return err
	}
	if unchecked != nil {
		if err := stream.Send(&agentapi.PullImageResponse{Progress: unchecked}); err != nil {
			return err
		}
	}
	decoder := json.NewDecoder(progress)
	for {
		var line json.RawMessage
		if err := decoder.Decode(&line); errors.Is(err, io.EOF) {
			return ctx.Err()
		} else if err != nil {
			return pullError(err)
		}
		// The engine reports a failed pull inside a successful response (Docker
		// and Podman both do, for a refused login too). Its text is not passed
		// on: a registry can put anything in it. A fixed error record says the
		// engine reported one, so Brine can tell it from a stream that broke,
		// and the call still ends in an error.
		var message struct {
			Error       string          `json:"error"`
			ErrorDetail json.RawMessage `json:"errorDetail"`
		}
		if json.Unmarshal(line, &message) != nil || message.Error != "" || message.ErrorDetail != nil {
			record := EnginePullErrorRecord
			if engine.LoginAnswer(message.Error) {
				record = EnginePullLoginRecord
			}
			_ = stream.Send(&agentapi.PullImageResponse{Progress: []byte(record)})
			return agentapi.NewError(agentapi.ReasonInternal, "the engine could not pull the image")
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, line); err != nil {
			return pullError(err)
		}
		compact.WriteByte('\n')
		if err := stream.Send(&agentapi.PullImageResponse{Progress: compact.Bytes()}); err != nil {
			return err
		}
	}
}

// refusePull ends a pull that did not start.
func refusePull(stream grpc.ServerStreamingServer[agentapi.PullImageResponse], record string) error {
	if err := stream.SendHeader(nil); err != nil {
		return err
	}
	_ = stream.Send(&agentapi.PullImageResponse{Progress: []byte(record)})
	return agentapi.NewError(agentapi.ReasonInternal, "the engine refused the pull")
}

// pullErrorRecord is an engine's error record. text has nothing to escape.
func pullErrorRecord(text string) string { return "{\"error\":\"" + text + "\"}\n" }

// EnginePullErrorRecord is what the agent sends, in place of the engine's own
// text, when the engine reports a failed pull in its progress. It is the engine's
// error record with fixed text, so a reader that tells an error record from
// progress sees a known failure, not a stream that broke.
const EnginePullErrorRecord = "{\"error\":\"the engine reported a pull error\"}\n"

// EnginePullLoginRecord is EnginePullErrorRecord for an engine answer that is
// definitely a missing or wrong login.
const EnginePullLoginRecord = "{\"error\":\"" + agentapi.PullLoginText + "\"}\n"

// pullError never says a pull was not started: the engine may still be at it.
func pullError(err error) error {
	reason := agentapi.ReasonOf(engineError(err))
	if reason != agentapi.ReasonNotFound {
		reason = agentapi.ReasonInternal
	}
	return agentapi.NewError(reason, "the engine could not pull the image")
}

func (s *Service) RemoveImage(ctx context.Context, request *agentapi.RemoveImageRequest) (*agentapi.RemoveImageResponse, error) {
	if !imageIDPattern.MatchString(request.GetId()) {
		return nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "a full image ID is required")
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), changeTimeout)
	defer cancel()
	if _, err := s.identify(ctx); err != nil {
		return nil, err
	}
	// Forced removal on Podman also deletes the stopped containers that use the
	// image. Brine never removes containers this way.
	if request.GetForce() && s.Kind == agentapi.EngineKind_ENGINE_KIND_PODMAN {
		if err := s.checkImageUnused(ctx, request.GetId()); err != nil {
			return nil, err
		}
	}
	// A forced removal also takes an image from under a stopped container.
	if request.GetForce() {
		containers, err := s.Engine.ListContainers(ctx)
		if err != nil {
			return nil, engineError(err)
		}
		if engine.SetAsideUses(containers, request.GetId()) {
			return nil, agentapi.NewError(agentapi.ReasonBusy, "a container kept by an update or a take-over uses this image; recover the stack or remove the kept containers first")
		}
	}
	if err := s.Engine.RemoveImage(ctx, request.GetId(), request.GetForce()); err != nil {
		return nil, changeError(err)
	}
	return &agentapi.RemoveImageResponse{}, nil
}

// checkImageUnused refuses if any container, running or not, uses the image.
func (s *Service) checkImageUnused(ctx context.Context, id string) error {
	containers, err := s.Engine.ListContainers(ctx)
	if err != nil {
		return engineError(err)
	}
	id = strings.TrimPrefix(id, "sha256:")
	for _, c := range containers {
		switch strings.TrimPrefix(c.ImageID, "sha256:") {
		case id:
			return agentapi.NewError(agentapi.ReasonBusy, "a container uses this image; remove the container first")
		case "":
			return agentapi.NewError(agentapi.ReasonInternal, "the engine did not report every container's image")
		}
	}
	return nil
}

// leaveFree looks at the engine's disk before a pull onto it. full is the record
// that refuses one with fewer than minFree bytes free, and unknown the one that
// says the free space could not be read, which stops nothing.
func (s *Service) leaveFree(ctx context.Context, minFree int64) (full string, unknown []byte) {
	if minFree <= 0 {
		return "", nil
	}
	root := ""
	if details, err := s.hostDetails(ctx); err == nil {
		root = details.DataRoot
	}
	switch check := host.CheckDisk(root, minFree); {
	case check == nil:
		return "", nil
	case check.Status == host.CheckFail:
		return pullErrorRecord(agentapi.PullDiskFullText + check.Detail + " " + check.Remedy), nil
	}
	return "", []byte(`{"status":"` + agentapi.PullDiskUnknownStatus + `"}` + "\n")
}
