package hostdeploy

// What takes up a host's disk, and removing the images nothing uses. The host
// says what its containers use and what Dill keeps; Brine adds what its own
// records may still need. An image is removed only when both say nothing does.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/store"
)

var (
	// ErrDiskUnsupported is a host whose agent predates disk usage.
	ErrDiskUnsupported = errors.New("this host's agent cannot report disk usage; update the agent")
	// ErrReadOnlyHost is a removal on a host that only lets Brine read.
	ErrReadOnlyHost = errors.New("this host's agent is read-only; nothing was sent")
	// ErrImageSelection is a removal that names nothing or too much.
	ErrImageSelection = errors.New("choose between 1 and 500 images")
)

const (
	// maxRemoval is how many images one removal takes.
	maxRemoval = 500
	// reviewKeeps is how long the images of a plan nobody has applied are kept.
	reviewKeeps = 24 * time.Hour
	// keptRemovals is how many removal records are kept.
	keptRemovals = 50
	// diskDeadline is past the agent's own bound on the engine's slow call.
	diskDeadline = 150 * time.Second
)

// Outcomes of removing one image.
const (
	ImageRemoved = "removed"
	ImageInUse   = "in_use"
	ImageKept    = "kept"
	ImageUnknown = "unknown"
)

// UnusedImage is an image no container uses.
type UnusedImage struct {
	ID      string    `json:"id"`
	Names   []string  `json:"names"`
	Size    int64     `json:"size_bytes"`
	Created time.Time `json:"created,omitzero"`
	// Kept says why it stays. Empty means it can be removed, unless the
	// whole answer says why nothing can.
	Kept string `json:"kept,omitempty"`
	// Other means no record of a stack here ran it, so it is not chosen unasked.
	Other bool `json:"other,omitempty"`
}

// Amount is how many there are and the disk they take; nil is not reported.
type Amount struct {
	Count *int64 `json:"count,omitempty"`
	Bytes *int64 `json:"bytes,omitempty"`
}

// DiskUsage is one reading of a host's disk.
type DiskUsage struct {
	ReadAt time.Time `json:"read_at"`
	Images Amount    `json:"images"`
	// Unused is nil when the images or containers could not be listed.
	Unused            *Amount       `json:"unused_images,omitempty"`
	StoppedContainers Amount        `json:"stopped_containers"`
	Volumes           Amount        `json:"volumes"`
	BuildCache        Amount        `json:"build_cache"`
	UnusedImages      []UnusedImage `json:"image_list"`
	// NothingRemovable says why no image can be removed, when what is kept is
	// not known.
	NothingRemovable string `json:"nothing_removable,omitempty"`
}

// Removable are the images that can be removed, those of stacks here and those
// other tools left.
func (d *DiskUsage) Removable() (ours, others []UnusedImage) {
	if d.NothingRemovable != "" {
		return nil, nil
	}
	for _, i := range d.UnusedImages {
		switch {
		case i.Kept != "":
		case i.Other:
			others = append(others, i)
		default:
			ours = append(ours, i)
		}
	}
	return ours, others
}

// Kept are the unused images that stay, each with its reason.
func (d *DiskUsage) Kept() []UnusedImage {
	return slices.DeleteFunc(slices.Clone(d.UnusedImages), func(i UnusedImage) bool { return i.Kept == "" })
}

func (s *Service) diskClient(ctx context.Context, host string) (agentapi.HostServiceClient, *agentapi.DescribeResponse, error) {
	c, err := s.Dir.Client(host)
	if err != nil {
		return nil, nil, err
	}
	d, err := c.Describe(ctx, &agentapi.DescribeRequest{})
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_DISK_USAGE) {
		return nil, nil, ErrDiskUnsupported
	}
	return c, d, nil
}

// DiskUsage reads what takes up a host's disk. It is slow on a big engine, and
// is called only when a person asks.
func (s *Service) DiskUsage(ctx context.Context, host string) (*DiskUsage, error) {
	ctx, cancel := context.WithTimeout(ctx, diskDeadline)
	defer cancel()
	c, _, err := s.diskClient(ctx, host)
	if err != nil {
		return nil, err
	}
	answer, err := c.GetDiskUsage(ctx, &agentapi.GetDiskUsageRequest{})
	if err != nil {
		return nil, err
	}
	out := &DiskUsage{
		ReadAt: answer.GetObservedAt().AsTime(), Images: amountOf(answer.GetImages()),
		StoppedContainers: amountOf(answer.GetStoppedContainers()), Volumes: amountOf(answer.GetVolumes()),
		BuildCache: amountOf(answer.GetBuildCache()), NothingRemovable: answer.GetKeptUnknown(),
	}
	if answer.GetUnusedImages() != nil {
		unused := amountOf(answer.GetUnusedImages())
		out.Unused = &unused
	}
	mine, ran, err := s.recordedUse(answer.GetEngineId())
	if err != nil {
		out.NothingRemovable = "Brine could not read its own deploy records"
	}
	for _, i := range answer.GetDiskImages() {
		id := imageHex(i.GetId())
		image := UnusedImage{ID: i.GetId(), Names: i.GetNames(), Size: i.GetSizeBytes(), Kept: keptText(i.GetKept()), Other: !ran[id]}
		if i.GetCreatedAt() != nil {
			image.Created = i.GetCreatedAt().AsTime()
		}
		if image.Kept == "" {
			image.Kept = mine[id]
		}
		out.UnusedImages = append(out.UnusedImages, image)
	}
	slices.SortStableFunc(out.UnusedImages, func(a, b UnusedImage) int { return int(min(max(b.Size-a.Size, -1), 1)) })
	return out, nil
}

func amountOf(a *agentapi.Amount) Amount {
	if a == nil {
		return Amount{}
	}
	signed := func(v *uint64) *int64 {
		if v == nil {
			return nil
		}
		n := int64(min(*v, math.MaxInt64))
		return &n
	}
	return Amount{signed(a.Count), signed(a.Bytes)}
}

func keptText(kept string) string {
	switch kept {
	case "":
		return ""
	case "go_back":
		return "kept for going back"
	case "snapshot":
		return "needed to restore data"
	}
	return "named by Dill"
}

func imageHex(id string) string { return strings.TrimPrefix(id, "sha256:") }

// recordedUse reads, from the records made on one engine, the images Brine still
// needs with why, and every image a stack here was ever planned or run with.
// Any record that cannot be read is an error: it may name an image to keep.
func (s *Service) recordedUse(engine string) (kept map[string]string, ran map[string]bool, err error) {
	stacks, err := s.Store.Stacks()
	if err != nil {
		return nil, nil, err
	}
	kept, ran = map[string]string{}, map[string]bool{}
	for _, stack := range stacks {
		records, err := s.Store.List(stack)
		if err != nil {
			return nil, nil, err
		}
		// A deleted stack's records say what ran here, and keep nothing.
		var born time.Time
		gone := false
		if s.Known != nil {
			switch born, err = s.Known(stack); {
			case errors.Is(err, store.ErrStackNotFound):
				gone = true
			case err != nil:
				return nil, nil, err
			}
		}
		for _, r := range records {
			if r.EngineID != engine {
				continue
			}
			planned, used, err := recordImages(r)
			if err != nil {
				return nil, nil, err
			}
			for _, id := range slices.Concat(planned, used) {
				ran[id] = true
			}
			if gone || r.CreatedAt.Before(born) {
				continue
			}
			keep := func(ids []string, why string) {
				for _, id := range ids {
					kept[id] = why
				}
			}
			switch {
			case r.Unresolved():
				keep(slices.Concat(planned, used), "of a deploy that has no final answer")
			case r.State == StateReviewed && s.Store.now().Sub(r.CreatedAt) < reviewKeeps:
				keep(planned, "of a deploy waiting to be applied")
			case r.Succeeded():
				services, jobs, err := recordedImages(r)
				if err != nil {
					continue // it cannot be gone back to
				}
				for _, id := range services {
					kept[imageHex(id)] = "of a deploy Brine can go back to"
				}
				for _, id := range jobs {
					kept[imageHex(id)] = "of a deploy Brine can go back to"
				}
			}
		}
	}
	return kept, ran, nil
}

// recordImages are the images a record's plan and result name.
func recordImages(r *Record) (planned, used []string, err error) {
	add := func(to *[]string, id string) {
		if id = imageHex(id); id != "" {
			*to = append(*to, id)
		}
	}
	if len(r.Plan) > 0 {
		plan, err := PlanOf(r)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		for _, image := range plan.GetImages().GetItems() {
			add(&planned, image.GetId())
		}
	}
	if len(r.Result) > 0 {
		result := ResultOf(r)
		if result == nil {
			return nil, nil, ErrUnreadable
		}
		for _, res := range result.GetResources() {
			add(&used, res.GetImageId())
		}
	}
	return planned, used, nil
}

// Stacks are the names that have records.
func (s *Store) Stacks() ([]string, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var out []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// ImageChoice is one image of a review, by the ID and names it had then.
type ImageChoice struct {
	ID    string   `json:"id"`
	Names []string `json:"names"`
}

// ImageResult is what became of one chosen image.
type ImageResult struct {
	ID      string   `json:"id"`
	Names   []string `json:"names,omitempty"`
	Size    int64    `json:"size_bytes"`
	Outcome string   `json:"outcome"`
	Reason  string   `json:"reason,omitempty"`
}

// Removal is the record of one removal of images.
type Removal struct {
	At     time.Time     `json:"at"`
	Host   string        `json:"host"`
	Actor  string        `json:"actor,omitempty"`
	Images []ImageResult `json:"images"`
}

// Totals are how many were removed and their size, which shared layers make an
// upper bound of what was freed.
func (r *Removal) Totals() (removed int, size int64) {
	for _, i := range r.Images {
		if i.Outcome == ImageRemoved {
			removed, size = removed+1, size+i.Size
		}
	}
	return removed, size
}

// RemoveImages removes the chosen images of a review read at reviewed, one at a
// time, and records what became of each. It never forces and never prunes.
func (s *Service) RemoveImages(ctx context.Context, host string, reviewed time.Time, chosen []ImageChoice) (*Removal, error) {
	if len(chosen) == 0 || len(chosen) > maxRemoval || reviewed.IsZero() {
		return nil, ErrImageSelection
	}
	audit.NoteTarget(ctx, host, "", "")
	// What was begun is finished and recorded though the caller leaves.
	ctx = context.WithoutCancel(ctx)
	read, cancel := context.WithTimeout(ctx, diskDeadline)
	defer cancel()
	c, d, err := s.diskClient(read, host)
	if err != nil {
		return nil, err
	}
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY {
		return nil, ErrReadOnlyHost
	}
	if d.GetEngine().GetId() == "" {
		return nil, notDeployable(d)
	}
	list, err := c.ListImages(read, &agentapi.ListImagesRequest{})
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for _, i := range list.GetImages() {
		sizes[imageHex(i.GetId())] = i.GetSizeBytes()
	}
	mine, _, err := s.recordedUse(d.GetEngine().GetId())
	if err != nil {
		return nil, err
	}
	who, _, _ := auth.Who(ctx)
	removal := &Removal{At: s.Store.now().UTC(), Host: host, Actor: who}
	for _, x := range chosen {
		removal.Images = append(removal.Images, ImageResult{ID: x.ID, Names: x.Names, Size: sizes[imageHex(x.ID)], Outcome: ImageUnknown})
	}
	// Recorded before anything is sent, as unknown until the host answers.
	path, err := s.Store.saveRemoval("", removal)
	if err != nil {
		return nil, err
	}
	for i, x := range chosen {
		result := &removal.Images[i]
		if why := mine[imageHex(x.ID)]; why != "" {
			result.Outcome, result.Reason = ImageKept, why
			continue
		}
		each, done := context.WithTimeout(ctx, diskDeadline)
		answer, err := c.RemoveUnusedImage(each, &agentapi.RemoveUnusedImageRequest{Id: x.ID, Names: x.Names, ReviewedAt: timestamppb.New(reviewed)})
		done()
		if err != nil {
			// Not sent again. The reason names no more than that.
			result.Reason = "the host did not answer"
			continue
		}
		switch answer.GetOutcome() {
		case agentapi.ImageRemoval_IMAGE_REMOVAL_REMOVED:
			result.Outcome = ImageRemoved
		case agentapi.ImageRemoval_IMAGE_REMOVAL_IN_USE:
			result.Outcome = ImageInUse
		case agentapi.ImageRemoval_IMAGE_REMOVAL_KEPT:
			result.Outcome, result.Reason = ImageKept, answer.GetReason()
		}
	}
	removed, size := removal.Totals()
	audit.NoteObject(ctx, fmt.Sprintf("%d of %d images, %d bytes", removed, len(chosen), size))
	if _, err := s.Store.saveRemoval(path, removal); err != nil {
		return removal, err
	}
	return removal, nil
}

// removalDir is among the deploy records, so that Brine's backup has it.
func (s *Store) removalDir() string { return filepath.Join(s.dir, ".image-removals") }

func (s *Store) saveRemoval(path string, r *Removal) (string, error) {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	dir := s.removalDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if path == "" {
		// Names sort by time.
		f, err := os.CreateTemp(dir, fmt.Sprintf("%020d-*.json", r.At.UnixNano()))
		if err != nil {
			return "", err
		}
		path = f.Name()
		if err := f.Close(); err != nil {
			return "", err
		}
		if names, err := filepath.Glob(filepath.Join(dir, "*.json")); err == nil && len(names) > keptRemovals {
			for _, old := range names[:len(names)-keptRemovals] {
				_ = os.Remove(old)
			}
		}
	}
	tmp, err := os.CreateTemp(dir, ".removal-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err == nil {
		err = syncDir(dir)
	}
	return path, err
}

// LastRemoval is the newest record of a removal on host, or nil.
func (s *Store) LastRemoval(host string) (*Removal, error) {
	names, err := filepath.Glob(filepath.Join(s.removalDir(), "*.json"))
	if err != nil {
		return nil, err
	}
	for _, path := range slices.Backward(names) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		var r Removal
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnreadable, err)
		}
		if r.Host == host {
			return &r, nil
		}
	}
	return nil, nil
}
