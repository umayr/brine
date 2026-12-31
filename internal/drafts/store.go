// Package drafts keeps what an agent or a person proposes for a stack until an
// owner accepts or discards it. A draft is no stack's source: it lives in a folder of
// its own beside the stacks, which nothing that deploys, backs up or keeps
// history reads.
package drafts

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/durable"
	"github.com/umayr/brine/internal/ownerfile"
	"github.com/umayr/brine/internal/store"
)

// Folder is the drafts' folder in the data directory. Backups leave it out.
const Folder = "drafts"

// The limits. A stack's own source is limited apart, when a draft is accepted.
const (
	Life         = 14 * 24 * time.Hour
	MaxFiles     = 32
	MaxBytes     = 512 << 10 // of all files of a draft
	MaxNoteBytes = 1000
	MaxDrafts    = 100 // of people, and as many of tokens
	MaxPerStack  = 10
	MaxPerAuthor = 20

	// JSON can write one byte of text as six.
	maxDocument = 6*MaxBytes + 64<<10
	version     = 1
)

var (
	ErrNotFound = errors.New("there is no such draft; it may have been accepted, discarded or ended")
	// ErrChanged: the draft is not the one that was read.
	ErrChanged     = errors.New("the draft changed since it was opened; read it again")
	ErrUnavailable = errors.New("drafts cannot be read or saved")
	ErrFull        = errors.New("too many drafts are waiting; discard one, or wait for a person to look at them")
	ErrDamaged     = errors.New("this draft cannot be read; it can only be discarded")
)

// InputError is a draft that breaks a rule, in words for whoever sent it.
type InputError struct{ Why string }

func (e *InputError) Error() string { return e.Why }

func invalid(format string, args ...any) error { return &InputError{fmt.Sprintf(format, args...)} }

// Draft is a set of files for one stack.
type Draft struct {
	ID string `json:"id"`
	// Stack is the stack's name, and StackID the stack's ID, which a new stack
	// does not have yet.
	Stack   string        `json:"stack"`
	StackID store.StackID `json:"stack_id,omitempty"`
	// Host is the ID of the stack's paired host, "" on this machine. A new stack
	// is made there.
	Host string `json:"host,omitempty"`
	// New is a stack Brine does not have yet.
	New bool `json:"new,omitempty"`
	// Made tells the stack from another one of its name, and Base is the digest
	// of its source, both when the draft was saved. A new stack has neither.
	Made string `json:"made,omitempty"`
	Base string `json:"base,omitempty"`
	// Files are written over the source's files of those names. The others stay.
	Files map[string]string `json:"files"`
	// Note is what the author says of it: text to show, never to act on.
	Note string `json:"note,omitempty"`
	// Author is the token's name as the audit log has it, and AuthorID the token.
	// For a person's own draft both are their handle, and so is Maker.
	Author   string `json:"author"`
	AuthorID string `json:"author_id"`
	// Maker is the person who made the token. The draft is theirs too, where a
	// stack needs a second person.
	Maker   string    `json:"maker"`
	Created time.Time `json:"created"`
	Saved   time.Time `json:"saved"`
	Expires time.Time `json:"expires"`
}

// personPrefix starts the handle of a person who signs in through a provider.
// No token's ID has a colon, and a token's name in Author starts otherwise.
const personPrefix = "sso:"

// Person is whose the draft is when no token wrote it but a person.
func (d Draft) Person() (handle string, ok bool) {
	if !strings.HasPrefix(d.AuthorID, personPrefix) || d.Author != d.AuthorID || d.Maker != d.AuthorID {
		return "", false
	}
	return d.AuthorID, true
}

// sameStack reports whether two drafts are for one stack: by the ID, whatever
// it was named when each was saved, and a new one by its name.
func (d Draft) sameStack(o Draft) bool {
	return d.StackID == o.StackID && (d.StackID != "" || d.Stack == o.Stack && d.Host == o.Host)
}

// Digest names everything of a draft that a person reviews.
func (d Draft) Digest() string {
	h := sha256.New()
	for _, part := range []string{d.ID, d.Stack, fmt.Sprint(d.New), d.Made, d.Base, d.Note, d.Author, d.Maker} {
		fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	// A draft made before it had a host keeps its digest.
	if d.Host != "" {
		fmt.Fprintf(h, "host%d:%s", len(d.Host), d.Host)
	}
	hashFiles(h, d.Files)
	return hex.EncodeToString(h.Sum(nil))
}

// SourceDigest names a stack's source: its entrypoint and every file.
func SourceDigest(entrypoint string, files map[string]string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%d:%s", len(entrypoint), entrypoint)
	hashFiles(h, files)
	return hex.EncodeToString(h.Sum(nil))
}

func hashFiles(w io.Writer, files map[string]string) {
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(w, "%d:%s%d:", len(name), name, len(files[name]))
		_, _ = io.WriteString(w, files[name])
	}
}

// Over is a source with the draft's files written over it.
func (d Draft) Over(source map[string]string) map[string]string {
	out := make(map[string]string, len(source)+len(d.Files))
	maps.Copy(out, source)
	maps.Copy(out, d.Files)
	return out
}

// Entrypoint is the recipe of a stack that a draft makes.
const Entrypoint = "compose.pkl"

// Check reports what a draft's own content breaks, as an [InputError].
func (d Draft) Check() error {
	if err := store.ValidateStackName(d.Stack); err != nil {
		return invalid("%s", err)
	}
	if err := CheckFiles(d.Files); err != nil {
		return err
	}
	if _, ok := d.Files[Entrypoint]; d.New && !ok {
		return invalid("a new stack needs the file %s", Entrypoint)
	}
	if len(d.Note) > MaxNoteBytes || !plainText(d.Note) {
		return invalid("the note must be text of at most %d bytes", MaxNoteBytes)
	}
	return nil
}

// CheckFiles is the part of Check about files.
func CheckFiles(files map[string]string) error {
	if len(files) == 0 || len(files) > MaxFiles {
		return invalid("a draft has 1 to %d files", MaxFiles)
	}
	total := 0
	folded := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := store.ValidateProposedFile(name); err != nil {
			return invalid("%q cannot be a draft's file: %s", clip(name), err)
		}
		if other, taken := folded[strings.ToLower(name)]; taken {
			return invalid("%q and %q differ only in case", other, name)
		}
		folded[strings.ToLower(name)] = name
		if store.IsBinary([]byte(files[name])) {
			return invalid("%s is not text", name)
		}
		total += len(files[name])
	}
	for name := range files {
		for dir := name; strings.Contains(dir, "/"); {
			dir = dir[:strings.LastIndex(dir, "/")]
			if other, taken := folded[strings.ToLower(dir)]; taken {
				return invalid("%q is a file and a folder", other)
			}
		}
	}
	if total > MaxBytes {
		return invalid("a draft holds at most %d KiB", MaxBytes>>10)
	}
	return nil
}

func clip(name string) string {
	if len(name) > 80 {
		return strings.ToValidUTF8(name[:80], "") + "…"
	}
	return name
}

// plainText refuses what could hide or reorder text on a page.
func plainText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return r != '\n' && !unicode.IsPrint(r)
	})
}

// Store keeps drafts as one private file each. A nil Store has none and takes
// none.
type Store struct {
	dir string
	now func() time.Time
	// mu is held over every read and write, and while a draft is accepted. A
	// caller that also needs the stack's lock takes that first.
	mu sync.Mutex
	// waiting is what Waiting answers, until something here changes a draft.
	waiting *waiting
}

type waiting struct {
	drafts  []Ref
	damaged []string
}

// Ref is a draft without what it holds.
type Ref struct {
	ID, Stack, Author string
	StackID           store.StackID
	New               bool
	Saved, Expires    time.Time
	Host              string
	// Person says that a person proposed it, and no token.
	Person bool
}

// Waiting is List without the files, the newest first. Pages ask for it every
// few seconds, so it is read from the disk only after a change.
func (s *Store) Waiting() (live []Ref, damaged []string, err error) {
	if s == nil {
		return nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		all, damaged, err := s.all()
		if err != nil {
			return nil, nil, err
		}
		s.waiting = &waiting{damaged: damaged}
		for _, d := range all {
			_, person := d.Person()
			s.waiting.drafts = append(s.waiting.drafts, Ref{d.ID, d.Stack, d.Author, d.StackID, d.New, d.Saved, d.Expires, d.Host, person})
		}
	}
	for _, d := range s.waiting.drafts {
		if s.now().Before(d.Expires) {
			live = append(live, d)
		}
	}
	return live, slices.Clone(s.waiting.damaged), nil
}

// Open returns the drafts kept in dataDir. The folder is made with the first.
func Open(dataDir string) *Store {
	return &Store{dir: filepath.Join(dataDir, Folder), now: time.Now}
}

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidID reports whether id can name a draft.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// NewID is a draft's name, which cannot be guessed.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrUnavailable
	}
	return hex.EncodeToString(b[:]), nil
}

// folder checks the drafts' folder. exists is false when there is none yet.
func (s *Store) folder() (exists bool, err error) {
	info, err := os.Lstat(s.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false, ErrUnavailable
	}
	return true, nil
}

func (s *Store) path(id string) string { return filepath.Join(s.dir, id+".json") }

func (s *Store) read(id string) (Draft, error) {
	if !ValidID(id) {
		return Draft{}, ErrNotFound
	}
	fd, err := unix.Open(s.path(id), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return Draft{}, ErrNotFound
	}
	if err != nil {
		return Draft{}, ErrDamaged
	}
	f := os.NewFile(uintptr(fd), "draft")
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() > maxDocument {
		return Draft{}, ErrDamaged
	}
	data, err := io.ReadAll(io.LimitReader(f, maxDocument+1))
	if err != nil || len(data) > maxDocument {
		return Draft{}, ErrDamaged
	}
	var doc struct {
		Version int `json:"version"`
		Draft
	}
	d := json.NewDecoder(strings.NewReader(string(data)))
	d.DisallowUnknownFields()
	if d.Decode(&doc) != nil || d.Decode(new(any)) != io.EOF || doc.Version != version || doc.ID != id || doc.Expires.IsZero() || doc.Maker == "" || doc.Check() != nil {
		return Draft{}, ErrDamaged
	}
	// A draft saved before stacks had IDs: the stack's is its name.
	if !doc.New && doc.StackID == "" {
		doc.StackID = store.StackID(doc.Stack)
	}
	return doc.Draft, nil
}

func (s *Store) write(d Draft) error {
	s.waiting = nil
	data, err := json.Marshal(struct {
		Version int `json:"version"`
		Draft
	}{version, d})
	if err != nil || len(data) > maxDocument || ownerfile.Replace(s.path(d.ID), data) != nil {
		return ErrUnavailable
	}
	return nil
}

func (s *Store) sync() error {
	dir, err := os.Open(s.dir)
	if err != nil {
		return ErrUnavailable
	}
	defer dir.Close()
	if durable.Sync(dir) != nil {
		return ErrUnavailable
	}
	return nil
}

// all reads every draft, removing those that ended and what a crash left of a
// write. damaged are the IDs of those that cannot be read.
func (s *Store) all() (live []Draft, damaged []string, err error) {
	if exists, err := s.folder(); err != nil || !exists {
		return nil, nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, nil, ErrUnavailable
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			_ = os.Remove(filepath.Join(s.dir, e.Name()))
			continue
		}
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !ValidID(id) {
			continue
		}
		d, err := s.read(id)
		switch {
		case errors.Is(err, ErrNotFound):
		case err != nil:
			damaged = append(damaged, id)
		case !s.now().Before(d.Expires):
			_ = os.Remove(s.path(id))
		default:
			live = append(live, d)
		}
	}
	slices.SortFunc(live, func(a, b Draft) int {
		if c := b.Saved.Compare(a.Saved); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return live, damaged, nil
}

// List is every draft that has not ended, the newest first, and the IDs of
// those that cannot be read.
func (s *Store) List() (live []Draft, damaged []string, err error) {
	if s == nil {
		return nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.all()
}

// Get reads one draft.
func (s *Store) Get(id string) (Draft, error) {
	if s == nil {
		return Draft{}, ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.get(id)
}

func (s *Store) get(id string) (Draft, error) {
	exists, err := s.folder()
	if err != nil {
		return Draft{}, err
	}
	if !exists {
		return Draft{}, ErrNotFound
	}
	d, err := s.read(id)
	if err != nil {
		return Draft{}, err
	}
	if !s.now().Before(d.Expires) {
		_ = os.Remove(s.path(id))
		return Draft{}, ErrNotFound
	}
	return d, nil
}

// Save keeps d, with Author and AuthorID set by the caller. With an ID it
// replaces that draft, which must be the same author's and for the same stack,
// and keeps its end date.
func (s *Store) Save(d Draft) (Draft, error) {
	if s == nil {
		return Draft{}, ErrUnavailable
	}
	if err := d.Check(); err != nil {
		return Draft{}, err
	}
	if d.Author == "" || d.AuthorID == "" || d.Maker == "" || d.New != (d.StackID == "") || d.New != (d.Made == "") || d.New != (d.Base == "") {
		return Draft{}, ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.save(d)
}

// Propose keeps d, a person's, as their one open draft for its stack: it
// replaces the one there is, under its ID. may is asked while nothing else can
// change or accept a draft.
func (s *Store) Propose(d Draft, may func() error) (Draft, error) {
	if s == nil {
		return Draft{}, ErrUnavailable
	}
	if _, person := d.Person(); !person || d.New || d.StackID == "" || d.Made == "" || d.Base == "" || d.ID != "" {
		return Draft{}, ErrUnavailable
	}
	if err := d.Check(); err != nil {
		return Draft{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := may(); err != nil {
		return Draft{}, err
	}
	live, _, err := s.all()
	if err != nil {
		return Draft{}, err
	}
	if i := slices.IndexFunc(live, func(x Draft) bool { return x.AuthorID == d.AuthorID && x.sameStack(d) }); i >= 0 {
		d.ID = live[i].ID
	}
	return s.save(d)
}

// Withdraw removes a person's own drafts for a stack. may is as in Propose. It
// is ErrNotFound when there is none, such as one accepted just before.
func (s *Store) Withdraw(handle string, stack store.StackID, may func() error) error {
	if s == nil {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := may(); err != nil {
		return err
	}
	live, _, err := s.all()
	if err != nil {
		return err
	}
	found := false
	for _, d := range live {
		if who, person := d.Person(); person && who == handle && d.StackID == stack {
			found = true
			if err := s.remove(d.ID); err != nil {
				return err
			}
		}
	}
	if !found {
		return ErrNotFound
	}
	return nil
}

func (s *Store) save(d Draft) (Draft, error) {
	if exists, err := s.folder(); err != nil {
		return Draft{}, err
	} else if !exists {
		if os.Mkdir(s.dir, 0o700) != nil {
			return Draft{}, ErrUnavailable
		}
	}
	now := s.now().UTC()
	d.Saved = now
	if d.ID != "" {
		old, err := s.get(d.ID)
		if err != nil {
			return Draft{}, err
		}
		if old.AuthorID != d.AuthorID || !old.sameStack(d) || old.New != d.New {
			return Draft{}, ErrNotFound
		}
		d.Created, d.Expires = old.Created, old.Expires
		// A person who proposes again proposes anew. What a token saves again
		// ends when it was first going to, so that no draft waits for ever.
		if _, person := d.Person(); person {
			d.Expires = now.Add(Life)
		}
		return d, s.write(d)
	}
	live, damaged, err := s.all()
	if err != nil {
		return Draft{}, err
	}
	// What people propose and what tokens save are counted apart, so that
	// neither leaves the other no room. A draft that cannot be read is of both.
	_, person := d.Person()
	ofKind, ofStack, ofAuthor := len(damaged), 0, 0
	for _, x := range live {
		if _, other := x.Person(); other != person {
			continue
		}
		ofKind++
		if x.sameStack(d) {
			ofStack++
		}
		if x.AuthorID == d.AuthorID {
			ofAuthor++
		}
	}
	if ofKind >= MaxDrafts || ofStack >= MaxPerStack || ofAuthor >= MaxPerAuthor {
		return Draft{}, ErrFull
	}
	if d.ID, err = NewID(); err != nil {
		return Draft{}, err
	}
	d.Created, d.Expires = now, now.Add(Life)
	return d, s.write(d)
}

// Accept removes the draft once do has saved it as the source. Only one accept
// or change runs at a time, and digest must be the draft's that was reviewed, so
// of two that accept it at once the second finds it gone.
func (s *Store) Accept(id, digest string, do func(Draft) error) error {
	if s == nil {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.get(id)
	if err != nil {
		return err
	}
	if d.Digest() != digest {
		return ErrChanged
	}
	if err := do(d); err != nil {
		return err
	}
	s.waiting = nil
	// The source is saved. A draft that stays was made from an earlier one, so it
	// cannot be accepted again.
	_ = os.Remove(s.path(id))
	_ = s.sync()
	return nil
}

// Discard removes a draft, also one that cannot be read.
func (s *Store) Discard(id string) error {
	if s == nil || !ValidID(id) {
		return ErrNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remove(id)
}

func (s *Store) remove(id string) error {
	s.waiting = nil
	if exists, err := s.folder(); err != nil {
		return err
	} else if !exists {
		return ErrNotFound
	}
	if err := os.Remove(s.path(id)); errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	} else if err != nil {
		return ErrUnavailable
	}
	return s.sync()
}

// Forget removes every draft for a stack that was deleted.
func (s *Store) Forget(stack store.StackID) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	live, _, err := s.all()
	if err != nil {
		return err
	}
	for _, d := range live {
		if d.StackID == stack {
			err = errors.Join(err, s.remove(d.ID))
		}
	}
	return err
}
