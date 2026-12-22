//go:build linux || darwin

package projectsnapshot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// References is what currently holds staged trees. Every reference source
// stays locked until Release, so nothing can start using a tree mid-removal.
type References struct {
	Stages  map[string][]string // stage ID to the kinds of reference holding it
	Blocked []string            // why the references are incomplete or uncertain
	Release func()
}

// Maintenance describes one report or reclamation of a staging root.
type Maintenance struct {
	Root    string
	Catalog string // optional; records of reclaimed trees are removed
	MinAge  time.Duration
	Reclaim bool
	// References is called once, after the admission lock is held, with the
	// journals registered for the root.
	References func(context.Context, []string) References

	checkpoint func(string) error // test fault injection
}

// Tree is one staged directory. Bytes are logical file lengths, as admission
// counts them; inodes are its directories and files.
type Tree struct {
	ID          string    `json:"stageId"`
	State       string    `json:"state"` // published, incomplete or reclaiming
	Bytes       int64     `json:"bytes"`
	Inodes      int       `json:"inodes"`
	ModifiedAt  time.Time `json:"modifiedAt"`
	References  []string  `json:"references,omitempty"`
	Reclaimable bool      `json:"reclaimable"`
	Reclaimed   bool      `json:"reclaimed,omitempty"`

	name string
	stat unix.Stat_t
}

// Usage is the outcome of a maintenance pass, describing the root as it was
// found. Reclaimable is false for every tree while anything blocks.
type Usage struct {
	// LimitBytes and LimitTrees are the admission budget. FreeBytes is what the
	// filesystem has left for this user, which admission does not reserve.
	LimitBytes int64 `json:"limitBytes"`
	LimitTrees int   `json:"limitTrees"`
	FreeBytes  int64 `json:"filesystemFreeBytes"`

	Trees   []Tree   `json:"trees"`
	Blocked []string `json:"blocked,omitempty"`
}

var ErrReclaimBlocked = errors.New("reclamation blocked; nothing was removed")

// Maintain reports a staging root and, with Reclaim, removes its unreferenced
// trees older than MinAge. It holds the admission lock throughout: exclusive to
// reclaim, so no receiver can be writing, and shared to report. On an error
// Usage still marks the trees already reclaimed.
func Maintain(ctx context.Context, m Maintenance) (Usage, error) {
	usage := Usage{LimitBytes: stagingBytes, LimitTrees: stagingStages, Trees: []Tree{}}
	if m.References == nil || m.MinAge < 0 {
		return usage, errors.New("invalid maintenance request")
	}
	rootfd, _, _, err := privateDir(m.Root)
	if err != nil {
		return usage, errors.New("staging root unavailable")
	}
	defer unix.Close(rootfd)
	var root unix.Stat_t
	if unix.Fstat(rootfd, &root) != nil {
		return usage, errors.New("staging root unavailable")
	}
	var fsys unix.Statfs_t
	if unix.Fstatfs(rootfd, &fsys) != nil {
		return usage, errors.New("staging root unavailable")
	}
	usage.FreeBytes = int64(fsys.Bavail) * int64(fsys.Bsize)
	catalog := -1
	if m.Catalog != "" {
		fd, dev, ino, err := privateDir(m.Catalog)
		if err != nil {
			return usage, errors.New("snapshot catalog unavailable")
		}
		defer unix.Close(fd)
		if dev == uint64(root.Dev) && ino == root.Ino {
			return usage, errors.New("catalog and stage roots must differ")
		}
		catalog = fd
	}
	lock := unix.LOCK_SH
	if m.Reclaim {
		lock = unix.LOCK_EX
	}
	if err := unix.Flock(rootfd, lock|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return usage, ErrStagingBusy
		}
		return usage, ErrStagingInventory
	}

	registered, registryErr := readRegistry(rootfd, root)
	references := m.References(ctx, registered)
	if references.Release != nil {
		defer references.Release()
	}
	usage.Blocked = references.Blocked
	if registryErr != nil {
		usage.Blocked = append(usage.Blocked, registryErr.Error())
	}
	trees, err := inventory(ctx, rootfd, root)
	if err != nil {
		return usage, err
	}
	usage.Trees = trees

	present := map[string]bool{}
	for i := range usage.Trees {
		t := &usage.Trees[i]
		present[t.ID] = true
		t.References = references.Stages[t.ID]
		if t.State == "reclaiming" && len(t.References) != 0 {
			usage.Blocked = append(usage.Blocked, "a partly reclaimed tree is referenced")
		}
	}
	for id := range references.Stages {
		if !present[id] {
			// Most likely the wrong journal or staging root was named.
			usage.Blocked = append(usage.Blocked, "a referenced tree is missing from the staging root")
			break
		}
	}
	if len(usage.Blocked) != 0 {
		if m.Reclaim {
			return usage, ErrReclaimBlocked
		}
		return usage, nil
	}
	now := time.Now()
	for i := range usage.Trees {
		t := &usage.Trees[i]
		// Removal updates directory times, so resuming ignores age.
		t.Reclaimable = len(t.References) == 0 && (t.State == "reclaiming" || now.Sub(t.ModifiedAt) >= m.MinAge)
	}
	if !m.Reclaim {
		return usage, nil
	}
	for i := range usage.Trees {
		t := &usage.Trees[i]
		if !t.Reclaimable {
			continue
		}
		if err := m.remove(ctx, rootfd, catalog, root, t); err != nil {
			return usage, fmt.Errorf("reclamation interrupted; run it again: %w", err)
		}
		t.Reclaimed = true
	}
	return usage, nil
}

func inventory(ctx context.Context, rootfd int, root unix.Stat_t) ([]Tree, error) {
	trees := []Tree{}
	err := scanAdmissionDir(ctx, rootfd, ".", root, func(fd int, name string) error {
		if ok, err := registryEntry(fd, name, root); ok {
			return err
		}
		prefix, st, err := stageEntry(fd, name, root)
		if err != nil {
			return err
		}
		t := Tree{ID: strings.TrimPrefix(name, prefix), State: "published", name: name, stat: st}
		switch prefix {
		case incompletePrefix:
			t.State = "incomplete"
		case reclaimingPrefix:
			t.State = "reclaiming"
		}
		err = walkStage(ctx, fd, name, root, st, func(st unix.Stat_t) error {
			t.Inodes++
			if st.Mode&unix.S_IFMT == unix.S_IFREG {
				t.Bytes += st.Size
			}
			if modified := time.Unix(st.Mtim.Unix()).UTC(); modified.After(t.ModifiedAt) {
				t.ModifiedAt = modified
			}
			return nil
		})
		trees = append(trees, t)
		return err
	})
	slices.SortFunc(trees, func(a, b Tree) int { return strings.Compare(a.ID, b.ID) })
	return trees, err
}

// remove first renames the tree so an interrupted removal can never pass for a
// published stage, then drops its catalog record, then its contents.
func (m Maintenance) remove(ctx context.Context, rootfd, catalog int, root unix.Stat_t, t *Tree) error {
	step := func(name string) error {
		if m.checkpoint != nil {
			if err := m.checkpoint(name); err != nil {
				return err
			}
		}
		return ctx.Err()
	}
	if err := step("start"); err != nil {
		return err
	}
	name := reclaimingPrefix + t.ID
	if t.name != name {
		if err := renameNoReplace(rootfd, t.name, rootfd, name); err != nil {
			return err
		}
	}
	// Sync even when resuming: the earlier rename may not be durable.
	if err := unix.Fsync(rootfd); err != nil {
		return err
	}
	if err := step("renamed"); err != nil {
		return err
	}
	if catalog >= 0 {
		if err := unix.Unlinkat(catalog, t.ID, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return err
		}
		if err := unix.Fsync(catalog); err != nil {
			return err
		}
	}
	if err := step("unrecorded"); err != nil {
		return err
	}
	if err := removeDir(rootfd, name, root, t.stat, 0, func() error { return step("removing") }); err != nil {
		return err
	}
	return unix.Fsync(rootfd)
}

// removeDir unlinks a stage directory using anchored, no-follow opens.
func removeDir(parent int, name string, root, want unix.Stat_t, depth int, step func() error) error {
	if depth >= MaximumLimits().Depth {
		return ErrStagingInventory
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	dir := os.NewFile(uintptr(fd), "staged directory")
	defer dir.Close()
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil || st.Dev != want.Dev || st.Ino != want.Ino {
		return ErrStagingInventory
	}
	names, err := dir.Readdirnames(-1) // bounded by the inventory just taken
	if err != nil && err != io.EOF {
		return err
	}
	for _, child := range names {
		st, err := admissionStat(fd, child, root)
		if err != nil {
			return err
		}
		if st.Mode&unix.S_IFMT == unix.S_IFDIR {
			err = removeDir(fd, child, root, st, depth+1, step)
		} else {
			err = unix.Unlinkat(fd, child, 0)
		}
		if err == nil {
			err = step()
		}
		if err != nil {
			return err
		}
	}
	return unix.Unlinkat(parent, name, unix.AT_REMOVEDIR)
}
