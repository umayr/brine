package hostdeploy

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"google.golang.org/grpc"

	"github.com/umayr/brine/dill/host"
	"github.com/umayr/brine/internal/agentapi"
)

type readStream struct {
	grpc.ClientStream
	parts []*agentapi.ReadFilesResponse
}

func (r *readStream) Recv() (*agentapi.ReadFilesResponse, error) {
	if len(r.parts) == 0 {
		return nil, io.EOF
	}
	p := r.parts[0]
	r.parts = r.parts[1:]
	return p, nil
}

// readHost answers a read with what it was given.
type readHost struct {
	*fakeHost
	kind   string
	chunks []string
}

func (h readHost) ReadFiles(context.Context, *agentapi.ReadFilesRequest, ...grpc.CallOption) (grpc.ServerStreamingClient[agentapi.ReadFilesResponse], error) {
	parts := []*agentapi.ReadFilesResponse{{Part: &agentapi.ReadFilesResponse_Begin{Begin: &agentapi.FileEntry{Kind: h.kind}}}}
	for _, c := range h.chunks {
		parts = append(parts, &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Chunk{Chunk: []byte(c)}})
	}
	parts = append(parts, &agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_End{End: &agentapi.ReadFilesEnd{}}})
	return &readStream{parts: parts}, nil
}

func TestReadFilesWritesNoMoreOfAFileThanTheLimit(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		kind    string
		chunks  []string
		written string
		err     error
	}{
		"exactly the limit":  {host.FileKindFile, []string{"abc", "de"}, "abcde", nil},
		"one byte over":      {host.FileKindFile, []string{"abc", "def"}, "abc", ErrFileTooLarge},
		"one chunk over":     {host.FileKindFile, []string{"abcdef"}, "", ErrFileTooLarge},
		"over after it":      {host.FileKindFile, []string{"abcde", "f"}, "abcde", ErrFileTooLarge},
		"a folder is larger": {host.FileKindFolder, []string{"header", "file", "padding"}, "headerfilepadding", nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, _ := setup(t, newFake())
			s.Dir = dir{readHost{newFake(), c.kind, c.chunks}}
			var out bytes.Buffer
			err := s.ReadFiles(context.Background(), "h1", &agentapi.FileRef{Stack: "web"}, 5,
				func(*agentapi.FileEntry) error { return nil }, &out)
			if !errors.Is(err, c.err) || out.String() != c.written {
				t.Fatalf("wrote %q, %v", out.String(), err)
			}
		})
	}
}
