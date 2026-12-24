package agenthost

import (
	"bytes"
	"context"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/umayr/brine/dill/host"

	"github.com/umayr/brine/internal/agentapi"
)

// fakeFiles has one volume with one file.
type fakeFiles struct {
	data    []byte
	err     error
	hold    bool // A read waits after its first bytes until it is cancelled.
	started chan struct{}
	ref     host.FileRef
	limit   uint64
	root    string
}

func (f *fakeFiles) FilePlaces(_ context.Context, _, bindRoot string) ([]host.FilePlace, error) {
	f.root = bindRoot
	return []host.FilePlace{{Kind: host.Volume, Name: "app_data", Mounts: []host.FileMount{{Service: "web", Target: "/srv"}}, Closed: "closed"}}, f.err
}

func (f *fakeFiles) ListFiles(_ context.Context, ref host.FileRef) ([]host.FileEntry, bool, error) {
	f.ref = ref
	return []host.FileEntry{{Name: "raw\xff", Kind: host.FileKindFile, Size: 5, Modified: time.Unix(7, 0)}, {Name: "l", Kind: host.FileKindLink, Target: "/etc"}}, true, f.err
}

func (f *fakeFiles) ReadFile(ctx context.Context, ref host.FileRef, limit uint64, begin func(host.FileEntry) error, w io.Writer) error {
	f.ref, f.limit = ref, limit
	if err := begin(host.FileEntry{Name: "one", Kind: host.FileKindFile, Size: uint64(len(f.data))}); err != nil {
		return err
	}
	if _, err := w.Write(f.data); err != nil {
		return err
	}
	if f.hold {
		f.started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	return f.err
}

func reading(t *testing.T) (agentapi.HostServiceClient, *fakeFiles, *Service) {
	t.Helper()
	c, _, service := connect(t)
	files, deployer := &fakeFiles{started: make(chan struct{}, 1)}, newFakeDeployer()
	deployer.info.Files = true
	service.EnableDeploy(&Deploying{Deployer: deployer, Files: files, Snapshots: t.TempDir(), BindPath: func(stack string) (string, error) { return filepath.Join("/data", stack), nil }})
	return c, files, service
}

func readFiles(t *testing.T, ctx context.Context, c agentapi.HostServiceClient) (data []byte, begin *agentapi.FileEntry, last *agentapi.ReadFilesResponse, err error) {
	t.Helper()
	stream, err := c.ReadFiles(ctx, &agentapi.ReadFilesRequest{Ref: dataRef(), MaxBytes: 99})
	if err != nil {
		t.Fatal(err)
	}
	for {
		in, err := stream.Recv()
		if err == io.EOF {
			return data, begin, last, nil
		}
		if err != nil {
			return data, begin, last, err
		}
		if len(in.GetChunk()) > agentapi.MoveChunkBytes {
			t.Errorf("a chunk of %d bytes", len(in.GetChunk()))
		}
		data = append(data, in.GetChunk()...)
		if in.GetBegin() != nil {
			begin = in.GetBegin()
		} else if in.GetChunk() == nil {
			last = in
		}
	}
}

func dataRef() *agentapi.FileRef {
	return &agentapi.FileRef{Stack: "app", Kind: string(host.Volume), Name: "app_data", Path: []byte("a/raw\xff")}
}

func TestFilesAreOfferedOnlyWithDill(t *testing.T) {
	c, _, service := reading(t)
	offered := func() bool {
		described, err := c.Describe(t.Context(), &agentapi.DescribeRequest{})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(described.GetFeatures(), agentapi.Feature_FEATURE_FILES)
	}
	if !offered() {
		t.Error("not offered")
	}
	service.Access = func() agentapi.Access { return agentapi.Access_ACCESS_READ_ONLY }
	if offered() {
		t.Error("offered by a read-only agent")
	}
	service.Access = func() agentapi.Access { return agentapi.Access_ACCESS_DEPLOY }
	service.EnableDeploy(&Deploying{Deployer: newFakeDeployer(), Snapshots: t.TempDir()})
	if offered() {
		t.Error("offered without a reader")
	}
	_, err := c.ListFilePlaces(t.Context(), &agentapi.ListFilePlacesRequest{Stack: "app"})
	wantReason(t, err, agentapi.ReasonUnsupported)
}

func TestFilesPassThrough(t *testing.T) {
	c, files, _ := reading(t)
	places, err := c.ListFilePlaces(t.Context(), &agentapi.ListFilePlacesRequest{Stack: "app"})
	if err != nil || files.root != "/data/app" || len(places.GetPlaces()) != 1 || places.GetPlaces()[0].GetMounts()[0].GetTarget() != "/srv" || places.GetPlaces()[0].GetClosed() != "closed" {
		t.Error(places, files.root, err)
	}
	listed, err := c.ListFiles(t.Context(), &agentapi.ListFilesRequest{Ref: dataRef()})
	if err != nil || !listed.GetMore() || string(listed.GetEntries()[0].GetName()) != "raw\xff" || listed.GetEntries()[0].GetModifiedAt().GetSeconds() != 7 || string(listed.GetEntries()[1].GetTarget()) != "/etc" {
		t.Error(listed, err)
	}
	if want := (host.FileRef{Stack: "app", BindRoot: "/data/app", Kind: host.Volume, Name: "app_data", Path: "a/raw\xff"}); files.ref != want {
		t.Errorf("asked for %+v", files.ref)
	}
	files.data = bytes.Repeat([]byte("0123456789"), agentapi.MoveChunkBytes/4)
	data, begin, last, err := readFiles(t, t.Context(), c)
	if err != nil || last.GetEnd() == nil || begin.GetSizeBytes() != uint64(len(files.data)) || !bytes.Equal(data, files.data) || files.limit != 99 {
		t.Error(len(data), begin, last, err)
	}
	// A failure is a refusal, also after some data, and never an end.
	files.err = &host.Error{Reason: host.ReasonFileRefused, Detail: "it is a link"}
	if _, _, last, err = readFiles(t, t.Context(), c); err != nil || last.GetEnd() != nil || last.GetRefusal().GetDetail() != "it is a link" {
		t.Error(last, err)
	}
	if listed, err := c.ListFiles(t.Context(), &agentapi.ListFilesRequest{Ref: dataRef()}); err != nil || listed.GetRefusal().GetReason() != string(host.ReasonFileRefused) || len(listed.GetEntries()) != 0 {
		t.Error(listed, err)
	}
}

func TestFilesOneAtATime(t *testing.T) {
	was := filesTurn
	filesTurn = 20 * time.Millisecond
	t.Cleanup(func() { filesTurn = was })
	c, files, service := reading(t)
	files.hold, files.data = true, []byte("x")
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { defer close(ended); _, _, _, _ = readFiles(t, ctx, c) }()
	<-files.started
	_, err := c.ListFiles(t.Context(), &agentapi.ListFilesRequest{Ref: dataRef()})
	wantReason(t, err, agentapi.ReasonBusy)
	if _, err := c.ListFilePlaces(t.Context(), &agentapi.ListFilePlacesRequest{Stack: "app"}); err != nil {
		t.Error("what can be opened takes no turn:", err)
	}
	// Whoever leaves makes room for the next.
	filesTurn = 10 * time.Second
	cancel()
	<-ended
	if _, err := c.ListFiles(t.Context(), &agentapi.ListFilesRequest{Ref: dataRef()}); err != nil {
		t.Error(err)
	}
	// An agent that stops ends a read.
	go func() { _, _, _, _ = readFiles(t, t.Context(), c) }()
	<-files.started
	service.Shutdown(5 * time.Second)
	if _, err := c.ListFiles(t.Context(), &agentapi.ListFilesRequest{Ref: dataRef()}); agentapi.ReasonOf(err) != agentapi.ReasonBusy {
		t.Error("after the agent stopped:", err)
	}
}
