package hostdeploy

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/secretfiles"
	"github.com/umayr/brine/internal/store"
)

// NotCheckedError means a drift check cannot plan the deployed revision. Its
// words say why, in a few words that follow "not compared".
type NotCheckedError struct{ Why string }

func (e *NotCheckedError) Error() string { return e.Why }

// DriftPlan asks the host what Dill would change to bring the stack back to its
// deploy rec, with the files that deploy used, which stay on the host. Nothing
// is uploaded, written or saved, and no secret file is delivered: Dill reads the
// files the deploy left. variables must be the values that deploy used, which
// the record keeps only as a digest, so other values are not checked.
//
// The plan is Dill's own; Brine compares nothing of the running stack itself.
func (s *Service) DriftPlan(ctx context.Context, rec *Record, variables map[string]string) (*agentapi.DeployPlan, error) {
	if rec == nil || !IsDeploy(rec.ActionName()) || rec.SnapshotID == "" {
		return nil, &NotCheckedError{"the last deploy has no files to plan from"}
	}
	// A check never waits for, holds up or runs beside a request of Brine's on
	// the stack: while one is being planned or applied, or one has no final
	// answer, there is nothing settled to compare, and the next check asks
	// again. Dill's Plan takes no lock of its own, so a deploy that starts
	// during a check is not declined because of it.
	if s.busy(rec.StackID) {
		return nil, &NotCheckedError{"a request on this stack is being planned or applied"}
	}
	born, err := s.known(rec.StackID)
	if err != nil {
		return nil, err
	}
	if blocking, err := s.Store.UnresolvedSince(rec.StackID, born); err != nil {
		return nil, err
	} else if blocking != nil {
		return nil, &NotCheckedError{"request " + blocking.RequestID + " has no final answer yet"}
	}
	req := rec.request()
	if req.GetRecipe() == nil || req.GetRecipe().GetSnapshotId() != rec.SnapshotID {
		return nil, &NotCheckedError{"the last deploy's request cannot be read"}
	}
	if digest, err := s.Store.Digest(variables); err != nil {
		return nil, err
	} else if digest != rec.VariablesDigest {
		return nil, &NotCheckedError{"variables changed, and the earlier values are not kept"}
	}
	client, desc, err := s.describeInTime(ctx, rec.Host)
	if err != nil {
		return nil, err
	}
	if engine := desc.GetEngine().GetId(); engine != rec.EngineID {
		return nil, &NotCheckedError{"the host's engine changed since the last deploy"}
	}
	req.Recipe.Variables = variables
	// An update's pull is not replayed: a plan that pulls says what an update
	// would do, not whether the stack still runs what was deployed.
	req.Pull = agentapi.PullPolicy_PULL_POLICY_UNSPECIFIED
	// Nothing is applied, and Dill refuses to plan some rollbacks. The host's
	// defaults are those of the last deploy: a setting changed since is not the
	// stack changing.
	req.Rollback, req.MinFreeDisk = false, 0
	// What was done once to saved data is not asked again: a restore would plan
	// to recreate its service. The images it ran stay.
	req.Restore, req.AcceptData, req.SkipSnapshots, req.RemoveSnapshots = nil, nil, nil, false
	plan, err := s.planAsk(ctx, client, req)
	if err != nil && agentapi.ReasonOf(err) == agentapi.ReasonNotFound {
		return nil, &NotCheckedError{"the last deploy's files are no longer on the host"}
	}
	return plan, err
}

// Drifted is the changes in a plan that say the running stack differs from
// what was planned: none and keep leave a resource as it is, and an image that
// is pulled on every deploy says nothing about what runs.
func Drifted(plan *agentapi.DeployPlan) []*agentapi.PlannedChange {
	var out []*agentapi.PlannedChange
	for _, c := range plan.GetChanges() {
		switch c.GetVerb() {
		case "none", "keep", "pull":
		default:
			out = append(out, c)
		}
	}
	return out
}

// TagMoved reports whether change is no more than an image tag that moved, by
// an update or on the host: the container still runs what the deploy last ran
// it with, and its tag now names another image. rolledBack says that one of the
// later updates pulled that image and was rolled back. Anything else, or
// anything that was not recorded, is a change made outside Brine.
func TagMoved(last *Record, later []*Record, change *agentapi.PlannedChange) (moved, rolledBack bool) {
	res, fields := change.GetResource(), change.GetFields()
	if res.GetKind() != "container" || res.GetService() == "" || change.GetVerb() != "recreate" || len(fields) != 1 || fields[0].GetName() != "image_id" {
		return false, false
	}
	// The plan shows the first characters of an ID; a recorded one is whole.
	named := func(ids []string, short string) bool {
		return short != "" && slices.ContainsFunc(ids, func(id string) bool {
			return strings.HasPrefix(strings.TrimPrefix(id, "sha256:"), strings.TrimPrefix(short, "sha256:"))
		})
	}
	if !named(serviceImages(last, res.GetService()), fields[0].GetBefore()) || fields[0].GetAfter() == "" {
		return false, false
	}
	for _, rec := range later {
		if rec.ActionName() == ActionUpdate && rec.RollbackState() == RolledBack && named(serviceImages(rec, res.GetService()), fields[0].GetAfter()) {
			rolledBack = true
		}
	}
	return true, rolledBack
}

// WritesSecretFiles reports whether Brine writes any of the secret files the
// last successful deploy of the stack on host needed. False when the record
// cannot be read. It does not say who changed a file: Dill does not name the
// one that did, and Brine keeps no time or content of what it wrote.
func (s *Service) WritesSecretFiles(stack store.StackID, host string) bool {
	if s.Secrets == nil {
		return false
	}
	target := secretTarget(host)
	required, err := s.Secrets.Store.Applied(stack, target)
	if err != nil || len(required) == 0 {
		return false
	}
	written, err := s.Secrets.Store.Written(stack, target)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(required, func(r secretfiles.Requirement) bool { return slices.Contains(written, r.Name) })
}

// serviceImages are the image IDs a record names for a service: what its plan
// found under the tag and what its containers were made from.
func serviceImages(r *Record, service string) []string {
	var out []string
	if plan, err := PlanOf(r); err == nil {
		for _, image := range plan.GetImages().GetItems() {
			if slices.Contains(image.GetServices(), service) && image.GetId() != "" {
				out = append(out, image.GetId())
			}
		}
	}
	for _, res := range ResultOf(r).GetResources() {
		if res.GetResource().GetKind() == "container" && res.GetResource().GetService() == service && res.GetImageId() != "" {
			out = append(out, res.GetImageId())
		}
	}
	return out
}

// Digests name a project's source. Archive is what ArchiveDigest says of it.
// Files is of the entrypoint and of each file's name, kind and content alone: a
// Git archive also holds times, by which a file put back as it was differs.
type Digests struct{ Archive, Files string }

// DigestSource reads the project src uploads, without uploading anything.
func DigestSource(src Source, entrypoint string) (Digests, error) {
	if src.Archive == nil {
		return Digests{}, errors.New("no source")
	}
	archive, err := src.Archive()
	if err != nil {
		return Digests{}, &SourceError{err}
	}
	defer archive.Close()
	return digests(archive, entrypoint, nil)
}

// digests reads an archive whole. each, when set, is given every entry but the
// folders, with a reader of its content that it need not finish.
func digests(archive io.Reader, entrypoint string, each func(*tar.Header, io.Reader) error) (Digests, error) {
	whole, files := sha256.New(), sha256.New()
	fmt.Fprintf(files, "%q\n", entrypoint)
	read := io.TeeReader(archive, whole)
	for entries := tar.NewReader(read); ; {
		h, err := entries.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Digests{}, &SourceError{err}
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		content := sha256.New()
		if each != nil {
			if err := each(h, io.TeeReader(entries, content)); err != nil {
				return Digests{}, &SourceError{err}
			}
		}
		if _, err := io.Copy(content, entries); err != nil {
			return Digests{}, &SourceError{err}
		}
		fmt.Fprintf(files, "%q %q %t %q %x\n", h.Name, h.Typeflag, h.Mode&0o111 != 0, h.Linkname, content.Sum(nil))
	}
	if _, err := io.Copy(io.Discard, read); err != nil {
		return Digests{}, &SourceError{err}
	}
	return Digests{Archive: hex.EncodeToString(whole.Sum(nil)), Files: hex.EncodeToString(files.Sum(nil))}, nil
}

// noting is src that also sets files to the Digests.Files of what it uploads,
// or to "" when that cannot be told.
func (src Source) noting(entrypoint string, files *string) Source {
	open := src.Archive
	if open == nil {
		return src
	}
	src.Archive = func() (io.ReadCloser, error) {
		archive, err := open()
		file, ok := archive.(io.ReadSeeker)
		if err != nil || !ok {
			return archive, err
		}
		d, _ := digests(file, entrypoint, nil)
		*files = d.Files
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			archive.Close()
			return nil, err
		}
		return archive, nil
	}
	return src
}

// ArchiveDigest is the SHA-256 the host reports for the project src uploads,
// as an upload computes it, without uploading anything.
func ArchiveDigest(src Source) (string, error) {
	if src.Archive == nil {
		return "", errors.New("no source")
	}
	archive, err := src.Archive()
	if err != nil {
		return "", &SourceError{err}
	}
	defer archive.Close()
	h := sha256.New()
	if _, err := io.Copy(h, archive); err != nil {
		return "", &SourceError{err}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
