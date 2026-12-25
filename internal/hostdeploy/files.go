package hostdeploy

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
)

// ErrFilesUnsupported is a host whose agent cannot read a stack's data.
var ErrFilesUnsupported = errors.New("the host's agent cannot open a stack's data; update this host's agent")

// CanOpenFiles says why a host that describes itself as d cannot open its
// stacks' data, or nil.
func CanOpenFiles(d *agentapi.DescribeResponse) error {
	if d.GetDeploy() == nil {
		return notDeployable(d)
	}
	if !slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_FILES) {
		return ErrFilesUnsupported
	}
	return nil
}

func (s *Service) filesClient(ctx context.Context, host string) (agentapi.HostServiceClient, error) {
	client, desc, err := s.describe(ctx, host, ActionUp)
	if err != nil {
		return nil, err
	}
	return client, CanOpenFiles(desc)
}

// FilePlaces lists the volumes and folders of a stack that can be looked into.
func (s *Service) FilePlaces(ctx context.Context, host, stack string) ([]*agentapi.FilePlace, error) {
	client, err := s.filesClient(ctx, host)
	if err != nil {
		return nil, err
	}
	answer, err := client.ListFilePlaces(ctx, &agentapi.ListFilePlacesRequest{Stack: stack})
	if err != nil {
		return nil, err
	}
	if answer.GetRefusal() != nil {
		return nil, &Refused{Refusal: answer.GetRefusal()}
	}
	return answer.GetPlaces(), nil
}

// ListFiles lists a folder, and says whether there is more than it lists.
func (s *Service) ListFiles(ctx context.Context, host string, ref *agentapi.FileRef) (entries []*agentapi.FileEntry, more bool, err error) {
	client, err := s.filesClient(ctx, host)
	if err != nil {
		return nil, false, err
	}
	answer, err := client.ListFiles(ctx, &agentapi.ListFilesRequest{Ref: ref})
	if err != nil {
		return nil, false, err
	}
	if answer.GetRefusal() != nil {
		return nil, false, &Refused{Refusal: answer.GetRefusal()}
	}
	return answer.GetEntries(), answer.GetMore(), nil
}

// ReadFiles writes a file, or a folder as a tar archive, to w after begin was told
// which it is. Without an error, all of it was written.
func (s *Service) ReadFiles(ctx context.Context, host string, ref *agentapi.FileRef, limit uint64, begin func(*agentapi.FileEntry) error, w io.Writer) error {
	client, err := s.filesClient(ctx, host)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.ReadFiles(ctx, &agentapi.ReadFilesRequest{Ref: ref, MaxBytes: limit})
	if err != nil {
		return err
	}
	begun := false
	for {
		part, err := stream.Recv()
		switch {
		case errors.Is(err, io.EOF):
			return errors.New("the host ended the read before all of it was sent")
		case err != nil:
			return err
		case part.GetRefusal() != nil:
			return &Refused{Refusal: part.GetRefusal()}
		case part.GetBegin() != nil && !begun:
			begun, err = true, begin(part.GetBegin())
		case part.GetEnd() != nil && begun:
			return nil
		case begun:
			_, err = w.Write(part.GetChunk())
		default:
			err = errors.New("the host's answer cannot be read")
		}
		if err != nil {
			return err
		}
	}
}
