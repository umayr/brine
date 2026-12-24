package agenthost

import (
	"context"
	"io"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// Looking into a stack's data, see the calls in agent.proto. Dill decides what
// can be opened and reads it.

// FileReader is the part of Dill's host package that reads a stack's data.
// *host.Host is one.
type FileReader interface {
	FilePlaces(ctx context.Context, stack, bindRoot string) ([]host.FilePlace, error)
	ListFiles(context.Context, host.FileRef) (entries []host.FileEntry, more bool, err error)
	ReadFile(ctx context.Context, ref host.FileRef, limit uint64, begin func(host.FileEntry) error, w io.Writer) error
}

// filesTurn is how long a listing or read waits for the one before it: that of
// a person who clicks on ends within it. Tests shorten it.
var filesTurn = 10 * time.Second

// fileCall begins a call for a stack's data. root is the stack's data folder.
func (s *Service) fileCall(ctx context.Context, stack string) (f FileReader, root string, _ context.Context, end func(), err error) {
	d, err := s.deployer()
	if err != nil {
		return nil, "", nil, nil, err
	}
	if d.Files == nil {
		return nil, "", nil, nil, agentapi.NewError(agentapi.ReasonUnsupported, "this agent cannot read a stack's data")
	}
	if d.BindPath != nil {
		if root, err = d.BindPath(stack); err != nil {
			return nil, "", nil, nil, agentapi.NewError(agentapi.ReasonInvalidArgument, "the stack's name cannot be used")
		}
	}
	ctx, end, err = s.startMove(ctx, stack, "")
	return d.Files, root, ctx, end, err
}

// takeFiles waits for this host's one listing or read.
func (s *Service) takeFiles(ctx context.Context) (release func(), err error) {
	late := time.NewTimer(filesTurn)
	defer late.Stop()
	select {
	case s.deploying.files <- struct{}{}:
		return func() { <-s.deploying.files }, nil
	case <-late.C:
		return nil, agentapi.NewError(agentapi.ReasonBusy, "another listing or download is running on this host")
	case <-ctx.Done():
		return nil, engineError(ctx.Err())
	}
}

func (s *Service) ListFilePlaces(ctx context.Context, in *agentapi.ListFilePlacesRequest) (*agentapi.ListFilePlacesResponse, error) {
	f, root, ctx, end, err := s.fileCall(ctx, in.GetStack())
	if err != nil {
		return nil, err
	}
	defer end()
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	places, err := f.FilePlaces(ctx, in.GetStack(), root)
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		return &agentapi.ListFilePlacesResponse{Refusal: refusal}, err
	}
	out := &agentapi.ListFilePlacesResponse{}
	for _, p := range places {
		place := &agentapi.FilePlace{Kind: string(p.Kind), Name: p.Name, Unnamed: p.Unnamed, Closed: p.Closed}
		for _, m := range p.Mounts {
			place.Mounts = append(place.Mounts, &agentapi.FileMount{Service: m.Service, Target: m.Target})
		}
		out.Places = append(out.Places, place)
	}
	return fit(out)
}

func (s *Service) ListFiles(ctx context.Context, in *agentapi.ListFilesRequest) (*agentapi.ListFilesResponse, error) {
	f, root, ctx, end, err := s.fileCall(ctx, in.GetRef().GetStack())
	if err != nil {
		return nil, err
	}
	defer end()
	release, err := s.takeFiles(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	entries, more, err := f.ListFiles(ctx, fileRef(in.GetRef(), root))
	if err != nil {
		refusal, err := refusalOf(ctx, err)
		return &agentapi.ListFilesResponse{Refusal: refusal}, err
	}
	out := &agentapi.ListFilesResponse{More: more}
	for _, e := range entries {
		out.Entries = append(out.Entries, entryMessage(e))
	}
	return fit(out)
}

func (s *Service) ReadFiles(in *agentapi.ReadFilesRequest, stream agentapi.HostService_ReadFilesServer) error {
	f, root, ctx, end, err := s.fileCall(stream.Context(), in.GetRef().GetStack())
	if err != nil {
		return err
	}
	defer end()
	release, err := s.takeFiles(ctx)
	if err != nil {
		return err
	}
	defer release()
	out := &chunks{send: func(p []byte) error {
		return stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Chunk{Chunk: p}})
	}}
	begin := func(e host.FileEntry) error {
		out.busy.Store(true)
		err := stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Begin{Begin: entryMessage(e)}})
		out.busy.Store(err != nil)
		return err
	}
	if err := f.ReadFile(ctx, fileRef(in.GetRef(), root), in.GetMaxBytes(), begin, out); err != nil {
		refusal, err := refusalOf(ctx, err)
		if err != nil {
			return err
		}
		if !out.free() {
			return agentapi.NewError(agentapi.ReasonInternal, "the read ended while its caller was not reading")
		}
		return stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Refusal{Refusal: refusal}})
	}
	return stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_End{End: &agentapi.ReadFilesEnd{}}})
}

func fileRef(in *agentapi.FileRef, root string) host.FileRef {
	return host.FileRef{Stack: in.GetStack(), BindRoot: root, Kind: host.ResourceKind(in.GetKind()), Name: in.GetName(), Path: string(in.GetPath())}
}

func entryMessage(e host.FileEntry) *agentapi.FileEntry {
	return &agentapi.FileEntry{Name: []byte(e.Name), Kind: e.Kind, SizeBytes: e.Size, ModifiedAt: timestamppb.New(e.Modified), Target: []byte(e.Target)}
}
