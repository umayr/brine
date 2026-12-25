package main

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
)

// fixtureData is what the volume "<stack>_data" of every stack holds: its files
// by path. "live.log" changes while it is read.
var fixtureData = map[string]string{
	"config/settings.yaml": "title: Synthetic\n# <b>not markup</b>\nlinks:\n  - https://example.test\n",
	"config/empty.conf":    "",
	"live.log":             strings.Repeat("synthetic line\n", 20000),
	"logo.png":             "\x89PNG\r\n\x1a\n\x00synthetic",
	"uploads/a-folder-with-a-rather-long-name/another-folder-with-a-rather-long-name/2026/12/a-file-with-a-name-that-does-not-fit-on-a-phone.txt": "deep\n",
	"uploads/two\nlines.txt": "x\n",
}

const fixtureVolume, fixtureFolder = "volume", "folder"

func (fixtureAgent) ListFilePlaces(_ context.Context, r *agentapi.ListFilePlacesRequest) (*agentapi.ListFilePlacesResponse, error) {
	mount := func(service, target string) *agentapi.FileMount {
		return &agentapi.FileMount{Service: service, Target: target}
	}
	return &agentapi.ListFilePlacesResponse{Places: []*agentapi.FilePlace{
		{Kind: fixtureVolume, Name: r.GetStack() + "_data", Mounts: []*agentapi.FileMount{mount("web", "/srv"), mount("worker", "/data")}},
		{Kind: fixtureVolume, Name: "media-on-nfs", Mounts: []*agentapi.FileMount{mount("web", "/media")}, Closed: "it is not a plain local volume"},
		{Kind: fixtureFolder, Name: "data/cache", Mounts: []*agentapi.FileMount{mount("web", "/cache")}},
	}}, nil
}

func (fixtureAgent) ListFiles(_ context.Context, r *agentapi.ListFilesRequest) (*agentapi.ListFilesResponse, error) {
	at := string(r.GetRef().GetPath())
	entry := func(name, kind string, size int, target string) *agentapi.FileEntry {
		return &agentapi.FileEntry{Name: []byte(name), Kind: kind, SizeBytes: uint64(size), Target: []byte(target), ModifiedAt: timestamppb.New(time.Now().Add(-49 * time.Hour))}
	}
	out := &agentapi.ListFilesResponse{}
	if r.GetRef().GetKind() == fixtureFolder {
		return out, nil
	}
	seen := map[string]bool{}
	for file, text := range fixtureData {
		rest, inside := file, true
		if at != "" {
			rest, inside = strings.CutPrefix(file, at+"/")
		}
		name, _, deeper := strings.Cut(rest, "/")
		if !inside || seen[name] {
			continue
		}
		seen[name] = true
		if deeper {
			out.Entries = append(out.Entries, entry(name, "folder", 0, ""))
		} else {
			out.Entries = append(out.Entries, entry(name, "file", len(text), ""))
		}
	}
	if at == "" {
		out.Entries = append(out.Entries, entry("current", "link", 0, "/etc/passwd"), entry("disk.img", "file", 3<<30, ""), entry("app.sock", "socket", 0, ""))
	}
	slices.SortFunc(out.Entries, func(a, b *agentapi.FileEntry) int { return strings.Compare(string(a.GetName()), string(b.GetName())) })
	return out, nil
}

func (fixtureAgent) ReadFiles(r *agentapi.ReadFilesRequest, stream agentapi.HostService_ReadFilesServer) error {
	at := string(r.GetRef().GetPath())
	text, file := fixtureData[at]
	begin := &agentapi.FileEntry{Name: []byte(path.Base(at)), Kind: "file", SizeBytes: uint64(len(text))}
	refusal := func(detail string) error {
		return stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Refusal{Refusal: &agentapi.Refusal{Reason: "file_refused", Detail: detail}}})
	}
	if !file {
		begin.Kind, text = "folder", "a synthetic archive\n"
	} else if uint64(len(text)) > r.GetMaxBytes() {
		return refusal("it is larger than the limit")
	}
	if at == "" {
		begin.Name = []byte(r.GetRef().GetName())
	}
	if at == "uploads/two\nlines.txt" {
		return refusal("it changed while it was read")
	}
	if err := stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Begin{Begin: begin}}); err != nil {
		return err
	}
	if err := stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Chunk{Chunk: []byte(text[:len(text)/2])}}); err != nil {
		return err
	}
	if at == "live.log" {
		return refusal("it changed while it was read")
	}
	if err := stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_Chunk{Chunk: []byte(text[len(text)/2:])}}); err != nil {
		return err
	}
	return stream.Send(&agentapi.ReadFilesResponse{Part: &agentapi.ReadFilesResponse_End{End: &agentapi.ReadFilesEnd{}}})
}
