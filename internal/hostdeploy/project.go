package hostdeploy

import (
	"archive/tar"
	"crypto/sha256"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/umayr/brine/internal/agentapi"
)

// MaxProjectFile is the largest file whose content ReadProject keeps.
const MaxProjectFile = 4 << 20

// MaxProject is the most that the files ReadProject keeps may hold together, so
// that they stay small in memory. A file over MaxProjectFile is not kept, and
// does not count.
const MaxProject = 16 << 20

// MaxProjectRead is the most that all files of a source may hold together for
// ReadProject to read it, so that reading it ends.
const MaxProjectRead = 256 << 20

// sourceBound is MaxProjectRead, which a test lowers.
var sourceBound int64 = MaxProjectRead

// ProjectFile is a file a source uploads. Data is left out of one over
// MaxProjectFile, which Large marks.
type ProjectFile struct {
	Sum   [sha256.Size]byte
	Data  []byte
	Large bool
}

// Project is what a source uploads: its digests, the files of the project's
// folder by their path in it (Content), and the paths in the repository of what
// is packed from outside that folder.
type Project struct {
	Digests
	Folder  string
	Content map[string]ProjectFile
	Outside []string
	// TooLarge is a source over MaxProject or MaxProjectRead, of which nothing
	// else is said.
	TooLarge bool
}

// ReadProject reads what src uploads, without uploading anything. Links are not
// among the files.
func ReadProject(src Source, entrypoint string) (Project, error) {
	if src.Archive == nil {
		return Project{}, errors.New("no source")
	}
	archive, err := src.Archive()
	if err != nil {
		return Project{}, &SourceError{err}
	}
	defer archive.Close()
	out := Project{Content: map[string]ProjectFile{}}
	var total, kept int64
	over := false
	out.Digests, err = digests(archive, entrypoint, func(h *tar.Header, content io.Reader) error {
		if h.Typeflag == tar.TypeXGlobalHeader {
			out.Folder = h.PAXRecords[agentapi.ArchiveFolder]
			return nil
		}
		if h.Typeflag == tar.TypeReg {
			// From the header, before any of the file is read.
			total += h.Size
			if h.Size <= MaxProjectFile {
				kept += h.Size
			}
			if total > sourceBound || kept > MaxProject {
				over = true
				return errors.New("over the bound") // stops the reading
			}
		}
		name := h.Name
		if out.Folder != "" {
			within, ok := strings.CutPrefix(name, out.Folder+"/")
			if !ok {
				out.Outside = append(out.Outside, name)
				return nil
			}
			name = within
		}
		if h.Typeflag != tar.TypeReg {
			return nil
		}
		var file ProjectFile
		sum := sha256.New()
		data, err := io.ReadAll(io.TeeReader(io.LimitReader(content, MaxProjectFile+1), sum))
		if err == nil {
			_, err = io.Copy(sum, content)
		}
		if err != nil {
			return err
		}
		sum.Sum(file.Sum[:0])
		if file.Large = len(data) > MaxProjectFile; !file.Large {
			file.Data = slices.Clip(data)
		}
		out.Content[name] = file
		return nil
	})
	if over {
		return Project{TooLarge: true}, nil
	}
	return out, err
}
