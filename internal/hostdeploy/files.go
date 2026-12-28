package hostdeploy

import (
	"context"
	"errors"
	"io"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/store"
)

// ErrFileTooLarge is a read in which more of a file came than the limit allows.
var ErrFileTooLarge = errors.New("the host sent more of the file than the limit allows")

// FilePlaces lists the volumes and folders of a stack that can be looked into.
func (s *Service) FilePlaces(ctx context.Context, host string, stack store.StackID) ([]*agentapi.FilePlace, error) {
	name, err := s.nameOf(stack)
	if err != nil {
		return nil, err
	}
	client, _, err := s.describe(ctx, host)
	if err != nil {
		return nil, err
	}
	answer, err := client.ListFilePlaces(ctx, &agentapi.ListFilePlacesRequest{Stack: name})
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
	client, _, err := s.describe(ctx, host)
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
// which it is. Without an error, all of it was written. No more than limit bytes
// of a file are written; a folder's archive is larger than what it holds and is
// not counted.
func (s *Service) ReadFiles(ctx context.Context, on string, ref *agentapi.FileRef, limit uint64, begin func(*agentapi.FileEntry) error, w io.Writer) error {
	client, _, err := s.describe(ctx, on)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := client.ReadFiles(ctx, &agentapi.ReadFilesRequest{Ref: ref, MaxBytes: limit})
	if err != nil {
		return err
	}
	begun, file, left := false, false, limit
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
			begun, file = true, part.GetBegin().GetKind() == host.FileKindFile
			err = begin(part.GetBegin())
		case part.GetEnd() != nil && begun:
			return nil
		case begun:
			chunk := part.GetChunk()
			if file {
				if uint64(len(chunk)) > left {
					return ErrFileTooLarge
				}
				left -= uint64(len(chunk))
			}
			_, err = w.Write(chunk)
		default:
			err = errors.New("the host's answer cannot be read")
		}
		if err != nil {
			return err
		}
	}
}
