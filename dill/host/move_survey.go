package host

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/takeover"
	"golang.org/x/sys/unix"
)

// MoveReason is one reason not to move a stack, or with Warning one thing to
// know before it. Code is one of those below, a [Reason] or the ID of a
// [Check].
type MoveReason struct {
	Code     string
	Warning  bool
	Resource Resource
	Detail   string
	Remedy   string
}

// The codes of the reasons that only a move has.
const (
	// Of the old host.
	MoveAnonymousVolume = "anonymous_volume"
	MoveVolumeDriver    = "volume_driver"
	MoveVolumeInUse     = "volume_in_use"
	MoveVolumeMissing   = "volume_missing"
	MoveUnreadable      = "unreadable"
	MoveSpecialFiles    = "special_files"
	MoveNestedMount     = "nested_mount"
	MoveWholeFolder     = "whole_folder"
	MoveFileNotCopied   = "file_not_copied"
	// Of the new host.
	MoveEngineKind   = "engine_kind"
	MoveArchitecture = "architecture"
	MoveStackExists  = "stack_exists"
	MoveVolumeExists = "volume_exists"
	MoveFolderExists = "folder_exists"
	MoveDiskSpace    = "disk_space"
	MoveIDRange      = "id_range"
	// What the old host would send is not what the recipe says here.
	MoveRecipeDiffers = "recipe_differs"
	// Of either. The resource of MoveHelperImage is the image to pull.
	MoveHelperImage       = "helper_image"
	MoveRequestUnresolved = "request_unresolved"
	// Warnings.
	MoveAbsoluteFolder = "absolute_folder"
	MoveFixedNetwork   = "fixed_network"
	MoveSnapshotsStay  = "snapshots_stay"
	MoveSecretsStay    = "secret_files_stay"
	MoveVolumeNotNamed = "volume_not_named"
)

// MoveHost is what a host is, as far as a move cares.
type MoveHost struct {
	Engine       EngineKind
	Architecture string // as Go names it
	Rootless     bool
	// MaxID is the highest owner or group a file can have in a container. It is
	// zero when unknown.
	MaxID uint32
}

// MoveSurvey is what the old host found.
type MoveSurvey struct {
	Host    MoveHost
	Items   []MoveItem
	Reasons []MoveReason
}

// MoveTargetCheck is what the new host found. Plan is what the up after the move
// would do, without a digest. It is nil when there is none to show, which is a
// reason.
type MoveTargetCheck struct {
	Host    MoveHost
	Reasons []MoveReason
	Plan    *Plan
}

func stop(code string, resource Resource, text, remedy string) MoveReason {
	return MoveReason{Code: code, Resource: resource, Detail: detail(text, nil), Remedy: remedy}
}

func warn(code string, resource Resource, text string) MoveReason {
	return MoveReason{Code: code, Warning: true, Resource: resource, Detail: detail(text, nil)}
}

// asReason turns a refusal into a reason. Losing the engine or the caller is
// none: it stays an error.
func asReason(ctx context.Context, err error, values []string) (MoveReason, error) {
	if image, ok := errors.AsType[*missingImage](err); ok {
		return stop(MoveHelperImage, Resource{Kind: Image, Name: image.name}, image.Error(), "pull it"), nil
	}
	err = planError(ctx, err, values)
	var failure *Error
	if !errors.As(err, &failure) || ctx.Err() != nil || failure.Reason == ReasonEngineUnavailable || failure.Reason == ReasonInternal {
		return MoveReason{}, err
	}
	return stop(string(failure.Reason), Resource{}, cmp.Or(failure.Detail, "refused: "+string(failure.Reason)), ""), nil
}

// moveData is where a recipe keeps data.
type moveData struct {
	volumes map[string]*MoveItem // by engine name
	folders map[string]*MoveItem // by path in BindRoot, "." included
	outside map[string][]string  // absolute folders, with the services
	// saves are the volumes and folders only snapshot commands use: what they
	// store belongs to the engine it was saved on.
	saves []string
}

func dataOf(ev *evaluated) (moveData, error) {
	d := moveData{volumes: map[string]*MoveItem{}, folders: map[string]*MoveItem{}, outside: map[string][]string{}}
	saves := map[string]bool{}
	for _, w := range ev.cfg.StorageWorkloads() {
		if w.Workload == nil {
			continue
		}
		mounts, err := w.Workload.NormalizedVolumes()
		if err != nil {
			return d, &Error{Reason: ReasonInvalidConfig, Detail: detail(err.Error(), ev.values)}
		}
		service := w.Name
		if w.Job {
			service = ""
		}
		saving := strings.HasPrefix(w.Name, config.SnapshotWorkload("")) && w.Job
		add := func(items map[string]*MoveItem, kind ResourceKind, name string, m config.VolumeMount) {
			if saving {
				// Workloads come before the snapshots of their services.
				if items[name] == nil {
					saves[name] = true
				}
				return
			}
			item := items[name]
			if item == nil {
				item = &MoveItem{Kind: kind, Name: name}
				items[name] = item
			}
			if kind == Volume {
				item.External = item.External || m.External || m.Declaration != nil && m.Declaration.Ownership == config.VolumeExternal
				if m.Declaration != nil && len(m.Declaration.Labels) > 0 {
					item.Labels = m.Declaration.Labels
				}
			}
			if service != "" && !slices.Contains(item.Services, service) {
				item.Services = append(item.Services, service)
			}
		}
		for _, m := range mounts {
			switch {
			case m.Type == "volume" && m.EngineName(ev.stack) != "":
				add(d.volumes, Volume, m.EngineName(ev.stack), m)
			case m.Type != "bind":
			default:
				source := filepath.Clean(m.Source)
				if rel, ok := within(ev.bindRoot, source); ok {
					add(d.folders, Folder, filepath.ToSlash(rel), m)
				} else if !orchestrator.SystemFolder(source) && !saving {
					d.outside[source] = append(d.outside[source], w.Name)
				}
			}
		}
	}
	d.saves = slices.Sorted(maps.Keys(saves))
	return d, nil
}

// moveRequest is the up that a move prepares.
func moveRequest(stack string, recipe Recipe) Request {
	return Request{Stack: stack, Action: Up, Recipe: &recipe, AllowPrivileged: true}
}

// SurveyMove says, on the old host, what a move would copy and why it cannot,
// with the stack running or not. It changes nothing, and reads the name and
// size of every file but no content. measuring, if set, is given the item being
// read, again and again. What it cannot find out is a reason not to move.
func (h *Host) SurveyMove(ctx context.Context, stack string, recipe Recipe, measuring func(MoveItem)) (MoveSurvey, error) {
	ev, err := h.evaluate(ctx, moveRequest(stack, recipe))
	if err != nil {
		return MoveSurvey{}, err
	}
	c, err := h.openMove(ctx, stack, false, true)
	if err != nil {
		return MoveSurvey{}, err
	}
	defer c.close()
	s := &surveying{moveCall: c, ev: ev, measuring: measuring}
	if err := s.source(ctx); err != nil {
		return MoveSurvey{}, planError(ctx, err, ev.values)
	}
	return s.MoveSurvey, nil
}

type surveying struct {
	*moveCall
	MoveSurvey
	ev        *evaluated
	measuring func(MoveItem)
	noImage   bool // nothing can be measured
	free      moveFree
}

func (s *surveying) add(r ...MoveReason) { s.Reasons = append(s.Reasons, r...) }

// refused adds what err says as a reason, or returns it.
func (s *surveying) refused(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	r, err := asReason(ctx, err, s.ev.values)
	if err == nil {
		s.add(r)
	}
	return err
}

// common is what both hosts look at.
func (s *surveying) common(ctx context.Context) error {
	host, free, err := s.facts(ctx)
	s.Host = host
	if err != nil {
		s.noImage = true
		if err := s.refused(ctx, err); err != nil {
			return err
		}
	}
	s.free = free
	blocking, err := s.host.state.Unresolved(ctx, s.engineID, s.stack)
	if err != nil {
		return journalError(err)
	}
	if blocking != "" {
		s.add(stop(MoveRequestUnresolved, Resource{}, "the outcome of request "+blocking+" is unknown", "check the stack on the host, then acknowledge the request"))
	}
	return nil
}

func (s *surveying) source(ctx context.Context) error {
	if err := s.common(ctx); err != nil {
		return err
	}
	h, ev := s.host, s.ev
	for _, err := range []error{h.notMoving(ctx, s.engine, s.engineID, s.stack), h.checkKept(s.stack)} {
		if err := s.refused(ctx, err); err != nil {
			return err
		}
	}
	// A file that blocks a deploy here would block it on the new host too.
	if _, err := h.shipping(ev); err != nil {
		if err := s.refused(ctx, err); err != nil {
			return err
		}
	}
	services := slices.Sorted(maps.Keys(ev.cfg.Services))
	left, err := h.leftovers(ctx, s.engine, s.engineID, s.stack, services)
	if err != nil {
		return err
	}
	for _, name := range services {
		if l := left[name]; l.blocks() {
			s.add(stop(string(ReasonDataUnknown), Resource{Kind: Container, Service: name}, l.refusal(s.stack).Error(), ""))
		}
	}
	own, err := s.containers(ctx)
	if err != nil {
		return err
	}
	if err := s.anonymous(ctx, own); err != nil {
		return err
	}
	data, err := dataOf(ev)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(data.volumes)) {
		if err := s.volume(ctx, *data.volumes[name], own); err != nil {
			return err
		}
	}
	if err := s.folders(ctx, data); err != nil {
		return err
	}
	return s.stays(ctx, data)
}

// size measures an item and adds it to what is copied.
func (s *surveying) size(ctx context.Context, item MoveItem, mount orchestrator.HelperMount) error {
	resource := Resource{Kind: item.Kind, Name: item.Name}
	if s.noImage {
		s.Items = append(s.Items, item)
		return nil
	}
	with := func(u used) MoveItem {
		item.SizeBytes, item.Files, item.MaxID = &u.bytes, &u.files, &u.maxID
		return item
	}
	u, err := s.measure(ctx, mount, func(u used) {
		if s.measuring != nil {
			s.measuring(with(u))
		}
	})
	var failure *Error
	switch {
	case errors.As(err, &failure) && failure.Reason == ReasonCopyFailed:
		s.Items = append(s.Items, MoveItem{Kind: item.Kind, Name: item.Name, External: item.External, Labels: item.Labels, Services: item.Services, Delivered: item.Delivered})
		s.add(stop(MoveUnreadable, resource, "its files cannot all be read: "+failure.Detail, ""))
		return nil
	case err != nil:
		return err
	}
	s.Items = append(s.Items, with(u))
	if u.device != "" {
		s.add(stop(MoveSpecialFiles, resource, "it holds the device "+u.device, "a move copies files, folders, links and pipes only"))
	}
	if u.nested != "" {
		s.add(stop(MoveNestedMount, resource, "another file system is mounted in it at "+u.nested, ""))
	}
	return nil
}

func (s *surveying) volume(ctx context.Context, item MoveItem, own []string) error {
	resource := Resource{Kind: Volume, Name: item.Name}
	v, err := s.engine.VolumeState(ctx, item.Name)
	if err != nil {
		return err
	}
	if v == nil {
		if item.External {
			s.add(stop(MoveVolumeMissing, resource, "the recipe declares it as external and it is not there", ""))
		}
		return nil // nothing was ever saved in it
	}
	if v.Driver != "local" || len(v.Options) > 0 {
		s.add(stop(MoveVolumeDriver, resource, "it is not a plain local volume", "move its data yourself"))
		return nil
	}
	for _, user := range v.Users {
		if !slices.Contains(own, user.Name) {
			s.add(stop(MoveVolumeInUse, resource, "container "+user.Name+", which is not of this stack, uses it too", "remove that container, or move the data yourself"))
			return nil
		}
	}
	return s.size(ctx, item, orchestrator.HelperMount{Volume: item.Name})
}

// anonymous refuses volumes without a name that hold something: a down leaves
// them behind.
func (s *surveying) anonymous(ctx context.Context, own []string) error {
	for _, name := range own {
		live, err := s.engine.InspectConfig(ctx, name)
		if errors.Is(err, orchestrator.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if _, _, previous := orchestrator.ParsePreviousName(name); previous {
			s.add(stop(string(ReasonUpdateInterrupted), Resource{Kind: Container, Name: name}, "an update set this container aside and did not settle it", "recover the stack"))
		}
		resource := Resource{Kind: Container, Name: name, Service: live.SystemLabels["dill.service"]}
		if live.VolumesUnread {
			s.add(stop(MoveAnonymousVolume, resource, orchestrator.ErrVolumesUnread.Error(), ""))
			continue
		}
		for _, m := range live.AnonymousVolumes {
			var u used
			err := error(&Error{Reason: ReasonCopyFailed})
			if !s.noImage {
				u, err = s.measure(ctx, orchestrator.HelperMount{Volume: m.Source}, nil)
			}
			var failure *Error
			if err != nil && !(errors.As(err, &failure) && failure.Reason == ReasonCopyFailed) {
				return err
			}
			if err != nil || u.files > 0 {
				s.add(stop(MoveAnonymousVolume, resource, "it has data at "+m.Target+" in a volume without a name", "give the volume a name in the recipe and move the data into it"))
			}
		}
	}
	return nil
}

func (s *surveying) folders(ctx context.Context, data moveData) error {
	root, err := os.OpenRoot(s.ev.bindRoot)
	if err != nil {
		if len(data.folders) == 0 {
			return nil
		}
		return &Error{Reason: ReasonInvalidRequest, Detail: "BindRoot cannot be read"}
	}
	defer root.Close()
	// In order, a folder comes before what is in it.
	var outer []string
	for _, rel := range slices.Sorted(maps.Keys(data.folders)) {
		resource := Resource{Kind: Folder, Name: rel}
		if rel == "." {
			s.add(stop(MoveWholeFolder, resource, "the recipe binds the stack's whole folder", "bind a folder in it"))
			return nil
		}
		if slices.ContainsFunc(outer, func(o string) bool { return covers(o, rel) }) {
			continue
		}
		info, err := plain(root, rel)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			continue // nothing was ever saved in it
		case err != nil:
			s.add(stop(MoveUnreadable, resource, fmt.Sprintf("it is not a plain folder: %v", err), ""))
			continue
		case !info.IsDir():
			if _, err := os.Lstat(filepath.Join(s.ev.root, filepath.FromSlash(rel))); err != nil || !info.Mode().IsRegular() {
				s.add(stop(MoveFileNotCopied, Resource{Kind: File, Name: rel}, "the recipe binds this one file, which is not part of the project", "bind the folder it is in, or add the file to the project"))
			}
			continue
		}
		outer = append(outer, rel)
		item := *data.folders[rel]
		if item.Delivered, err = s.host.delivered(s.stack, s.ev.bindRoot, rel); err != nil {
			return err
		}
		if err := s.size(ctx, item, orchestrator.HelperMount{Folder: filepath.Join(s.ev.bindRoot, filepath.FromSlash(rel))}); err != nil {
			return err
		}
	}
	return nil
}

// stays warns of what a move leaves behind or needs.
func (s *surveying) stays(ctx context.Context, data moveData) error {
	cfg := s.ev.cfg
	for _, folder := range slices.Sorted(maps.Keys(data.outside)) {
		s.add(warn(MoveAbsoluteFolder, Resource{Kind: Bind, Name: folder}, "it is outside the stack's folder: the new host must have it already, with its data"))
	}
	for _, n := range cfg.Networks {
		if !n.IsExternal() && (n.Driver == "macvlan" || n.Driver == "ipvlan" || n.IPv4 != nil || n.IPv6 != nil) {
			s.add(warn(MoveFixedNetwork, Resource{Kind: Network, Name: n.Name}, "its addresses are fixed: they must fit the new host's network"))
		}
	}
	records, err := s.host.readSnapshots(s.engineID, s.stack)
	if err != nil {
		return err
	}
	if kept := slices.ContainsFunc(records.Records, func(r SnapshotRecord) bool { return r.State != SnapshotRemoved }); kept || len(data.saves) > 0 {
		text := "saved snapshots stay on the old host"
		if len(data.saves) > 0 {
			text += ", in " + strings.Join(data.saves, ", ")
		}
		s.add(warn(MoveSnapshotsStay, Resource{}, text))
	}
	if s.ev.declaresFiles {
		s.add(warn(MoveSecretsStay, Resource{}, "the secret files on the old host stay there until you remove them"))
	}
	names, err := s.engine.ListStackVolumes(ctx, s.stack)
	if err != nil {
		return err
	}
	slices.Sort(names)
	for _, name := range names {
		if data.volumes[name] == nil && !slices.Contains(data.saves, name) {
			s.add(warn(MoveVolumeNotNamed, Resource{Kind: Volume, Name: name}, "the recipe no longer names it, so it is not copied"))
		}
	}
	return nil
}

// CheckMoveTarget says, on the new host, whether the stack that source describes
// can go there, and what the up would do once its data has arrived. It changes
// nothing.
func (h *Host) CheckMoveTarget(ctx context.Context, stack string, recipe Recipe, source MoveSurvey) (MoveTargetCheck, error) {
	c, err := h.openMove(ctx, stack, false, true)
	if err != nil {
		return MoveTargetCheck{}, err
	}
	defer c.close()
	s := &surveying{moveCall: c, ev: &evaluated{stack: stack, bindRoot: recipe.BindRoot}}
	plan, err := s.target(ctx, recipe, source)
	if err != nil {
		return MoveTargetCheck{}, planError(ctx, err, s.ev.values)
	}
	return MoveTargetCheck{Host: s.Host, Reasons: s.Reasons, Plan: plan}, nil
}

func (s *surveying) target(ctx context.Context, recipe Recipe, source MoveSurvey) (*Plan, error) {
	if err := s.common(ctx); err != nil {
		return nil, err
	}
	if source.Host.Engine != s.Host.Engine {
		s.add(stop(MoveEngineKind, Resource{}, fmt.Sprintf("the old host has %s and this one %s", source.Host.Engine, s.Host.Engine), ""))
	}
	if source.Host.Architecture != s.Host.Architecture {
		s.add(stop(MoveArchitecture, Resource{}, fmt.Sprintf("the old host is %s and this one %s: databases do not read each other's files", source.Host.Architecture, s.Host.Architecture), ""))
	}
	own, err := s.containers(ctx)
	if err != nil {
		return nil, err
	}
	if len(own) > 0 {
		s.add(stop(MoveStackExists, Resource{}, "a stack of this name has containers here: "+strings.Join(own, ", "), "remove that stack, or give one of them another name"))
	}
	volumes, folders := map[string]bool{}, map[string]bool{}
	var arriving []string
	var need struct{ volumes, folders uint64 }
	for _, item := range source.Items {
		resource := Resource{Kind: item.Kind, Name: item.Name}
		size := &need.volumes
		if item.Kind == Volume {
			volumes[item.Name] = true
			arriving = append(arriving, item.Name)
		} else {
			folders[item.Name], size = true, &need.folders
		}
		if item.SizeBytes == nil || item.MaxID == nil {
			s.add(stop(MoveUnreadable, resource, "its size and owners are not known", ""))
			continue
		}
		*size += *item.SizeBytes
		if !s.noImage && *item.MaxID > s.Host.MaxID {
			s.add(stop(MoveIDRange, resource, fmt.Sprintf("a file in it belongs to %d, and containers here have IDs up to %d", *item.MaxID, s.Host.MaxID), "give the user that runs the engine a larger range of subordinate IDs"))
		}
	}
	ev, err := s.host.evaluate(ctx, moveRequest(s.stack, recipe))
	if err := s.refused(ctx, err); err != nil {
		return nil, err
	}
	if ev != nil {
		s.ev = ev
		data, err := dataOf(ev)
		if err != nil {
			return nil, err
		}
		for name := range data.volumes {
			volumes[name] = true
		}
		s.named(data, source.Items)
		for rel := range data.folders {
			if _, err := os.Lstat(filepath.Join(ev.root, filepath.FromSlash(rel))); err != nil {
				folders[rel] = true
			}
		}
	}
	if err := s.taken(ctx, slices.Sorted(maps.Keys(volumes)), slices.Sorted(maps.Keys(folders))); err != nil {
		return nil, err
	}
	if err := s.room(need.volumes, need.folders); err != nil {
		return nil, err
	}
	moving := s.host.notMoving(ctx, s.engine, s.engineID, s.stack)
	if err := s.refused(ctx, moving); err != nil {
		return nil, err
	}
	if ev == nil || moving != nil {
		return nil, nil
	}
	// The up is refused beside these, and by then the old copy is stopped.
	held, err := takeover.Find(ctx, s.engine, s.host.takeOverScope(ev))
	if err != nil {
		return nil, err
	}
	for _, c := range held {
		if why := c.Beside(); why != "" {
			s.add(stop(CheckTakeOver, Resource{Kind: Container, Name: c.Name, Service: c.Service}, detail(why, ev.values), "stop that container, keeping its volumes"))
		}
	}
	if ev.declaresFiles {
		if err := s.refused(ctx, s.engine.SecretFilesSupported(ctx)); err != nil {
			return nil, err
		}
	}
	// As a draft it needs no secret file and has no digest to apply.
	ev.request.Draft, ev.arriving = true, arriving
	prepared, err := s.host.dryRun(ctx, ev)
	if err != nil {
		return nil, s.refused(ctx, err)
	}
	for _, check := range prepared.plan.Checks {
		if check.Status == CheckFail {
			s.add(stop(check.ID, check.Resource, check.Detail, check.Remedy))
		}
	}
	return &prepared.plan, nil
}

// named refuses items that the recipe, as evaluated here, does not name, or of
// which it says something else than the old host does.
func (s *surveying) named(data moveData, items []MoveItem) {
	for _, item := range items {
		resource := Resource{Kind: item.Kind, Name: item.Name}
		var named *MoveItem
		switch item.Kind {
		case Volume:
			named = data.volumes[item.Name]
		case Folder:
			named = data.folders[item.Name]
		}
		refuse := func(text, remedy string) {
			s.add(stop(MoveRecipeDiffers, resource, fmt.Sprintf("%s %s %s", item.Kind, item.Name, text), remedy))
		}
		const again = "review the move again"
		switch {
		case named == nil && item.Kind == Folder:
			// A full path in the old host's folder for the stack is outside of this one's.
			refuse("is not a folder that the recipe uses here", "if the recipe has its full path, write it relative to the stack's folder, such as ./data, and deploy that on the old host; then "+again)
		case named == nil:
			refuse("is not named by the recipe here", again)
		case item.External != named.External:
			refuse("is external in one reading of the recipe and not in the other", again)
		case !maps.Equal(item.Labels, named.Labels):
			refuse("has other labels in the recipe here", again)
		case !slices.Equal(item.Services, named.Services):
			refuse("is used by other services in the recipe here", again)
		}
	}
}

// taken refuses names that are in use: a move never writes into what is there.
func (s *surveying) taken(ctx context.Context, volumes, folders []string) error {
	for _, name := range volumes {
		v, err := s.engine.VolumeState(ctx, name)
		if err != nil {
			return err
		}
		if v != nil {
			s.add(stop(MoveVolumeExists, Resource{Kind: Volume, Name: name}, "a volume of this name exists here", "delete it if its data is not needed"))
		}
	}
	root, err := os.OpenRoot(s.ev.bindRoot)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || len(folders) == 0 {
			return nil
		}
		return &Error{Reason: ReasonInvalidRequest, Detail: "BindRoot cannot be read"}
	}
	defer root.Close()
	for _, rel := range folders {
		if why := occupied(root, rel); why != "" {
			s.add(stop(MoveFolderExists, Resource{Kind: Folder, Name: rel}, "it "+why, "delete it if its data is not needed"))
		}
	}
	return nil
}

// moveFree is the space on the file system that has a path.
type moveFree struct{ free, total uint64 }

// room refuses a copy that would not fit, with a margin.
func (s *surveying) room(volumes, folders uint64) error {
	refuse := func(need uint64, on moveFree, what string) {
		if need = need + need/20; need > on.free {
			s.add(stop(MoveDiskSpace, Resource{}, fmt.Sprintf("the %s need %d MiB and this host has %d MiB free for them", what, need>>20+1, on.free>>20), "free some space"))
		}
	}
	if folders == 0 {
		if volumes > 0 && !s.noImage {
			refuse(volumes, s.free, "volumes")
		}
		return nil
	}
	var st unix.Statfs_t
	if err := unix.Statfs(existing(s.ev.bindRoot), &st); err != nil {
		return &Error{Reason: ReasonInvalidRequest, Detail: "BindRoot cannot be read"}
	}
	block := uint64(st.Bsize)
	place := moveFree{free: uint64(st.Bavail) * block, total: uint64(st.Blocks) * block}
	switch {
	case s.noImage:
		refuse(folders, place, "folders")
	case place.total == s.free.total || place.free == s.free.free:
		refuse(volumes+folders, place, "volumes and folders")
	default:
		refuse(folders, place, "folders")
		refuse(volumes, s.free, "volumes")
	}
	return nil
}

// existing is the nearest folder above a path that is there.
func existing(path string) string {
	for {
		if _, err := os.Stat(path); err == nil || path == filepath.Dir(path) {
			return path
		}
		path = filepath.Dir(path)
	}
}

// moveFacts says which IDs a container has, and how much space its volumes.
var moveFacts = []string{"sh", "-c", `cat /proc/self/uid_map && echo && cat /proc/self/gid_map && echo && stat -f -c '%a %b %S' /data`}

// facts returns what the host is, also when the rest is not known.
func (s *surveying) facts(ctx context.Context) (MoveHost, moveFree, error) {
	host := MoveHost{Engine: s.host.kind, Architecture: runtime.GOARCH}
	var err error
	if host.Rootless, err = s.engine.Rootless(ctx); err != nil {
		return host, moveFree{}, planError(ctx, err, nil)
	}
	var out strings.Builder
	if err := s.run(ctx, moveFacts, nil, orchestrator.HelperMount{}, nil, &out); err != nil {
		return host, moveFree{}, err
	}
	unknown := moveError(ReasonCopyFailed, "the helper container did not say what this host is")
	parts := strings.Split(out.String(), "\n\n")
	if len(parts) != 3 {
		return host, moveFree{}, unknown
	}
	users, groups := highestID(parts[0]), highestID(parts[1])
	disk, err := numbers(strings.Fields(parts[2])...)
	if err != nil || len(disk) != 3 || users == 0 || groups == 0 {
		return host, moveFree{}, unknown
	}
	host.MaxID = min(users, groups)
	return host, moveFree{free: disk[0] * disk[2], total: disk[1] * disk[2]}, nil
}

// highestID is the last ID without a gap below it in a uid_map, or zero.
func highestID(table string) uint32 {
	ranges := map[uint64]uint64{}
	for line := range strings.Lines(table) {
		f, err := numbers(strings.Fields(line)...)
		if err != nil || len(f) != 3 {
			return 0
		}
		ranges[f[0]] = f[2]
	}
	var next uint64
	for ranges[next] > 0 {
		next += ranges[next]
	}
	if next == 0 {
		return 0
	}
	return uint32(min(next-1, math.MaxUint32-1))
}
