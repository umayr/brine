package hostdeploy

// What takes up a host's disk, and removing the images nothing uses. The host
// says what its containers use and what Dill keeps; Brine adds what its own
// records may still need. An image is removed only when both say nothing does.

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

var (
	// ErrReadOnlyHost is a change asked of a host that only lets Brine read.
	ErrReadOnlyHost = NewNotSent("this host's agent is read-only")
	// ErrImageSelection is a removal that names nothing or too much.
	ErrImageSelection = NewNotSent("choose between 1 and 500 images")
	// ErrReviewGone is a removal whose review was used, has ended or is of
	// another host.
	ErrReviewGone = NewNotSent("that list is no longer current; look at the disk usage again")
)

// strayRecords are deploy records of a stack Brine does not have and did not
// delete: its stacks may be unread, so what they keep is not known. Only a person
// can say that they keep nothing, by removing their folder.
type strayRecords struct {
	stack  string // the name, or the ID where the records cannot be read
	folder store.StackID
}

func (e strayRecords) Error() string {
	return "there are deploy records of stack " + e.stack + ", which Brine does not have. Once nothing of it is unfinished on its host, delete host-deploys/" + string(e.folder) + " in Brine's data folder"
}

const (
	// maxRemoval is how many images one removal takes.
	maxRemoval = 500
	// planKeeps is how long the images of a plan nobody has applied are kept.
	planKeeps = 24 * time.Hour
	// reviewLasts is how long a list of images may be removed from.
	reviewLasts = 15 * time.Minute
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
	// Review is what a removal from this list names; it serves once. Empty when
	// nothing can be removed.
	Review string `json:"review,omitempty"`
	Images Amount `json:"images"`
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

// review is a list of images as it was shown, and what Brine knew then.
type review struct {
	host     string
	made     time.Time
	observed *timestamppb.Timestamp // by the host's clock
	state    string
	images   map[string]UnusedImage
}

// DiskUsage reads what takes up a host's disk. It is slow on a big engine, and
// is called only when a person asks.
func (s *Service) DiskUsage(ctx context.Context, host string) (*DiskUsage, error) {
	ctx, cancel := context.WithTimeout(ctx, diskDeadline)
	defer cancel()
	c, _, err := s.connect(ctx, host)
	if err != nil {
		return nil, err
	}
	// Before the host is asked, so that what changes meanwhile counts as later.
	use, useErr := s.recordedUse()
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
	if useErr != nil {
		out.NothingRemovable = whyNoRecords(useErr)
	}
	mine, ran := use.of(answer.GetEngineId())
	shown := map[string]UnusedImage{}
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
		if image.Kept == "" {
			shown[image.ID] = image
		}
	}
	slices.SortStableFunc(out.UnusedImages, func(a, b UnusedImage) int { return cmp.Compare(b.Size, a.Size) })
	if out.NothingRemovable == "" && len(shown) > 0 {
		out.Review = s.keepReview(review{host: host, made: s.Store.now(), observed: answer.GetObservedAt(), state: use.state, images: shown})
	}
	return out, nil
}

func (s *Service) keepReview(r review) string {
	id := rand.Text()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reviews == nil {
		s.reviews = map[string]review{}
	}
	for old, x := range s.reviews {
		if r.made.Sub(x.made) > reviewLasts {
			delete(s.reviews, old)
		}
	}
	s.reviews[id] = r
	return id
}

// takeReview gives out a review once, for its own host, while it lasts.
func (s *Service) takeReview(id, host string) (review, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.reviews[id]
	if !ok || r.host != host {
		return review{}, ErrReviewGone
	}
	delete(s.reviews, id)
	if s.Store.now().Sub(r.made) > reviewLasts {
		return review{}, ErrReviewGone
	}
	return r, nil
}

func whyNoRecords(err error) string {
	if stray, ok := errors.AsType[strayRecords](err); ok {
		return stray.Error()
	}
	return "Brine could not read its own stacks and deploy records"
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
	case "recipe":
		return "named in a stack file"
	}
	return "named by Dill"
}

func imageHex(id string) string { return strings.TrimPrefix(id, "sha256:") }

// recorded is what Brine's records say, and a digest of them and of the stacks,
// which differs once a stack, deploy or plan changed.
type recorded struct {
	state   string
	engines map[string]*engineUse
}

type engineUse struct {
	kept map[string]string // image ID to why
	ran  map[string]bool   // every image a stack here was ever planned or run with
}

func (r recorded) of(engine string) (kept map[string]string, ran map[string]bool) {
	if u := r.engines[engine]; u != nil {
		return u.kept, u.ran
	}
	return nil, nil
}

// recordedUse reads every record. Any that cannot be read is an error, as is
// one of a stack that is missing: either may name an image to keep.
func (s *Service) recordedUse() (recorded, error) {
	out := recorded{engines: map[string]*engineUse{}}
	digest := sha256.New()
	state, err := s.StackState()
	if err != nil {
		return out, err
	}
	fmt.Fprintln(digest, state)
	stacks, err := s.Store.Stacks()
	if err != nil {
		return out, err
	}
	for _, stack := range stacks {
		records, err := s.Store.List(stack)
		if err != nil {
			if _, known := s.Known(stack); errors.Is(known, store.ErrStackNotFound) && !s.Store.deleted(stack) {
				return out, strayRecords{string(stack), stack}
			}
			return out, err
		}
		// The records of a stack deleted here say what ran, and keep nothing.
		var born time.Time
		gone := false
		if len(records) > 0 {
			switch known, err := s.Known(stack); {
			case errors.Is(err, store.ErrStackNotFound):
				if !s.Store.deleted(stack) {
					return out, strayRecords{records[0].Stack, stack}
				}
				gone = true
			case err != nil:
				return out, err
			default:
				born = known.CreatedAt
			}
		}
		// Records come newest first: on each engine, what came after the last
		// deploy that succeeded.
		succeeded := map[string]bool{}
		for _, r := range records {
			fmt.Fprintln(digest, stack, r.RequestID, r.UpdatedAt.UnixNano(), r.State, r.Outcome, gone)
			planned, used, err := recordImages(r)
			if err != nil {
				return out, err
			}
			u := out.engines[r.EngineID]
			if u == nil {
				u = &engineUse{map[string]string{}, map[string]bool{}}
				out.engines[r.EngineID] = u
			}
			all := slices.Concat(planned, used)
			for _, id := range all {
				u.ran[id] = true
			}
			if gone || r.CreatedAt.Before(born) {
				continue
			}
			keep := func(ids []string, why string) {
				for _, id := range ids {
					u.kept[imageHex(id)] = why
				}
			}
			switch {
			case r.Unresolved():
				keep(all, "of a deploy that has no final answer")
			case r.State == StateReviewed:
				if s.Store.now().Sub(r.CreatedAt) < planKeeps {
					keep(planned, "of a deploy waiting to be applied")
				}
			case r.Succeeded():
				succeeded[r.EngineID] = true
				services, jobs, err := recordedImages(r)
				if err != nil {
					continue // it cannot be gone back to
				}
				keep(slices.Collect(maps.Values(services)), "of a deploy Brine can go back to")
				keep(slices.Collect(maps.Values(jobs)), "of a deploy Brine can go back to")
			case IsDeploy(r.ActionName()) && !succeeded[r.EngineID]:
				keep(all, "of a deploy that failed")
			}
		}
	}
	out.state = hex.EncodeToString(digest.Sum(nil))
	return out, nil
}

// useStamp changes whenever what recordedUse reads does. It is empty when that
// is not known, or changed so recently that it may change again within the same
// tick of the file system's clock.
func (s *Service) useStamp() string {
	stacks, err := s.Store.Stacks()
	if err != nil {
		return ""
	}
	var out strings.Builder
	state, err := s.StackState()
	if err != nil {
		return ""
	}
	fmt.Fprintln(&out, state)
	for _, stack := range stacks {
		at, err := s.Store.Stamp(stack)
		if err != nil || time.Since(at) < 2*time.Second {
			return ""
		}
		fmt.Fprintln(&out, stack, at.UnixNano())
	}
	return out.String()
}

// MarkDeleted notes that the stack's records are of one deleted here.
func (s *Store) MarkDeleted(stack store.StackID) error {
	dir, err := s.stackDir(stack)
	if err != nil {
		return err
	}
	s.forgetStack(dir)
	f, err := os.OpenFile(filepath.Join(dir, deletedMark), os.O_CREATE|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil // it has no records
	}
	if err != nil {
		return err
	}
	return f.Close()
}

// deletedMark stands among a stack's records until one is saved again.
const deletedMark = ".deleted"

func (s *Store) deleted(stack store.StackID) bool {
	dir, err := s.stackDir(stack)
	if err != nil {
		return false
	}
	_, err = os.Stat(filepath.Join(dir, deletedMark))
	return err == nil
}

// StackDeleted notes a stack Brine deleted, so that its records keep nothing.
func (s *Service) StackDeleted(stack store.StackID) error { return s.Store.MarkDeleted(stack) }

// UnreadableStackDeleted is StackDeleted for a stack whose data could not be
// read, so that nothing checked its requests first. Its records are left as they
// are where one has no final answer or cannot be read.
func (s *Service) UnreadableStackDeleted(stack store.StackID) error {
	open, err := s.Store.Unresolved(stack)
	if err != nil {
		return err
	}
	if open != nil {
		return &BlockedError{open}
	}
	return s.Store.MarkDeleted(stack)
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
			return nil, nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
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
func (s *Store) Stacks() ([]store.StackID, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
	}
	var out []store.StackID
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, store.StackID(e.Name()))
		}
	}
	return out, nil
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

// RemoveImages removes the chosen images of a review, one at a time, and
// records what became of each. It never forces and never prunes.
func (s *Service) RemoveImages(ctx context.Context, host, reviewID string, chosen []string) (*Removal, error) {
	if len(chosen) == 0 || len(chosen) > maxRemoval {
		return nil, ErrImageSelection
	}
	audit.NoteTarget(ctx, host, "", "")
	// What was begun is finished and recorded though the caller leaves.
	ctx = context.WithoutCancel(ctx)
	read, cancel := context.WithTimeout(ctx, diskDeadline)
	defer cancel()
	c, d, err := s.connect(read, host)
	if err != nil {
		return nil, err
	}
	if d.GetAccess() != agentapi.Access_ACCESS_DEPLOY {
		return nil, ErrReadOnlyHost
	}
	seen, err := s.takeReview(reviewID, host)
	if err != nil {
		return nil, err
	}
	who, _, _ := auth.Who(ctx)
	removal := &Removal{At: s.Store.now().UTC(), Host: host, Actor: who}
	for _, id := range chosen {
		image, ok := seen.images[id]
		if !ok {
			return nil, ErrReviewGone
		}
		removal.Images = append(removal.Images, ImageResult{ID: id, Names: image.Names, Size: image.Size, Outcome: ImageUnknown})
	}
	// Recorded before anything is sent, as unknown until the host answers.
	path, err := s.Store.saveRemoval("", removal)
	if err != nil {
		return nil, err
	}
	// rest keeps every image from i on, and says why.
	rest := func(i int, why string) {
		for ; i < len(removal.Images); i++ {
			removal.Images[i].Outcome, removal.Images[i].Reason = ImageKept, why
		}
	}
	lastRead := ""
	for i := range removal.Images {
		result := &removal.Images[i]
		// Looked at again right before each one, and read again if it changed.
		if now := s.useStamp(); now == "" || now != lastRead {
			switch use, err := s.recordedUse(); {
			case err != nil:
				rest(i, "not removed: "+whyNoRecords(err))
			case use.state != seen.state:
				rest(i, "not removed: a stack or deploy changed; look again")
			}
			lastRead = now
		}
		if result.Outcome == ImageKept {
			break
		}
		each, done := context.WithTimeout(ctx, diskDeadline)
		answer, err := c.RemoveUnusedImage(each, &agentapi.RemoveUnusedImageRequest{Id: result.ID, Names: result.Names, ReviewedAt: seen.observed})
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
		case agentapi.ImageRemoval_IMAGE_REMOVAL_STOPPED:
			rest(i, "not removed: "+answer.GetReason())
		}
		if answer.GetOutcome() == agentapi.ImageRemoval_IMAGE_REMOVAL_STOPPED {
			break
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
	return path, ownerfile.Replace(path, data)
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
			return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}
		var r Removal
		if err := json.Unmarshal(data, &r); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnreadable, err)
		}
		if r.Host == host {
			return &r, nil
		}
	}
	return nil, nil
}
