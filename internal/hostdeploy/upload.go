package hostdeploy

import (
	"context"
	"crypto/sha256"
	"io"

	"google.golang.org/grpc/status"

	"github.com/umayr/brine/internal/agentapi"
)

// Source is the project to deploy.
type Source struct {
	Kind     string // "workspace" or "git"
	Revision string
	// Archive returns the tar of the project. It is called once.
	Archive func() (io.ReadCloser, error)
}

// SourceError is a failure to read the stack's own files, as opposed to the
// host refusing or dropping an upload. Only it means "Brine could not read the
// project".
type SourceError struct{ err error }

func (e *SourceError) Error() string { return e.err.Error() }

func (e *SourceError) Unwrap() error { return e.err }

func (s *Service) planUpload(ctx context.Context, c agentapi.HostServiceClient, in PlanInput) (*agentapi.UploadProjectResponse, error) {
	return bounded(ctx, PlanUploadTimeout, PhaseUpload, func(ctx context.Context) (*agentapi.UploadProjectResponse, error) {
		return s.upload(ctx, c, in)
	})
}

func (s *Service) upload(ctx context.Context, c agentapi.HostServiceClient, in PlanInput) (_ *agentapi.UploadProjectResponse, err error) {
	defer func() {
		if uploadBusy(err) {
			err = ErrHostBusy
		}
	}()
	// Everything that has the host evaluate the current source comes by here.
	if err := s.mayEvaluate(ctx, in); err != nil {
		return nil, &SourceError{err}
	}
	archive, err := in.Source.Archive()
	if err != nil {
		return nil, &SourceError{err}
	}
	defer archive.Close()
	// A draft may have been accepted while the files were read.
	if err := s.mayEvaluate(ctx, in); err != nil {
		return nil, &SourceError{err}
	}
	stream, err := c.UploadProject(ctx)
	if err != nil {
		return nil, err
	}
	if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Begin{Begin: &agentapi.UploadBegin{Stack: in.Stack}}}); err != nil {
		return nil, uploadError(stream, err)
	}
	h := sha256.New()
	buf := make([]byte, chunkSize)
	for {
		n, rerr := archive.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			chunk := append([]byte(nil), buf[:n]...)
			if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_Chunk{Chunk: chunk}}); err != nil {
				return nil, uploadError(stream, err)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, &SourceError{rerr}
		}
	}
	if err := stream.Send(&agentapi.UploadProjectRequest{Part: &agentapi.UploadProjectRequest_End{End: &agentapi.UploadEnd{Sha256: h.Sum(nil)}}}); err != nil {
		return nil, uploadError(stream, err)
	}
	return stream.CloseAndRecv()
}

const chunkSize = 256 << 10

// uploadBusy reports whether an agent refused an upload because others are
// running. Releases up to v0.19 say so as a limit, by these words.
func uploadBusy(err error) bool {
	switch agentapi.ReasonOf(err) {
	case agentapi.ReasonBusy:
		return true
	case agentapi.ReasonLimitExceeded:
		return status.Convert(err).Message() == "too many uploads are running"
	}
	return false
}

// uploadError prefers the agent's own answer to the bare end of the stream.
func uploadError(stream agentapi.HostService_UploadProjectClient, sendErr error) error {
	if _, err := stream.CloseAndRecv(); err != nil {
		return err
	}
	return sendErr
}
