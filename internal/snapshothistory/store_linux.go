//go:build linux

package snapshothistory

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"golang.org/x/crypto/hkdf"
	"golang.org/x/sys/unix"
)

const (
	identityName               = ".brine-snapshothistory.identity"
	objectPrefix               = "object-"
	pendingPrefix              = ".pending-"
	formatVersion              = byte(1)
	payloadVersion             = "brine.snapshot-history/1"
	maxObjectCiphertextBytes   = 32 << 20
	maxArchiveEntries          = 4096
	directoryBatchEntries      = 128
	maxRestartDiscoveryObjects = 256
	restartCursorBytes         = 5 + 12 + 2*sha256.Size + 16
)

// Test-only fault seams. Production code never assigns them; they prove
// publication boundaries and a real directory-sync error without a runtime knob.
var testFault func(string) error
var testDirectorySync func(int) error

type store struct {
	mu             sync.Mutex
	root           *os.File
	rootPath       string
	key            [32]byte
	storeID        [32]byte
	maxBytes       int64
	maxOperations  int
	failed, closed bool
}

func validateOptions(options Options) (*os.File, [32]byte, Options, error) {
	var zero [32]byte
	if options.MaxBytes == 0 {
		options.MaxBytes = DefaultMaxBytes
	}
	if options.MaxOperations == 0 {
		options.MaxOperations = DefaultMaxOperations
	}
	if options.MaxBytes <= 0 || options.MaxOperations <= 0 || options.MaxOperations >= maxArchiveEntries || options.StoreID == zero {
		return nil, zero, options, ErrUnavailable
	}
	for _, p := range []*string{&options.ArchiveDir, &options.KeyFile, &options.WorkspaceDir} {
		if !filepath.IsAbs(*p) || filepath.Clean(*p) != *p || *p == "/" {
			return nil, zero, options, ErrUnavailable
		}
	}
	// These paths are required to be literal, symlink-free canonical paths. The
	// descriptor traversal below proves that for paths which hold private state.
	for _, pair := range [][2]string{{options.ArchiveDir, options.WorkspaceDir}, {options.KeyFile, options.ArchiveDir}, {options.KeyFile, options.WorkspaceDir}} {
		if overlaps(pair[0], pair[1]) {
			return nil, zero, options, ErrUnavailable
		}
	}
	root, err := openPrivateDirectory(options.ArchiveDir)
	if err != nil {
		return nil, zero, options, ErrUnavailable
	}
	key, err := readKey(options.KeyFile)
	if err != nil {
		root.Close()
		return nil, zero, options, ErrUnavailable
	}
	// Check WorkspaceDir through no-follow traversal too. It is not opened for
	// contents, only so a symlink alias cannot defeat the non-overlap assertion.
	workspace, err := openTrustedDirectory(options.WorkspaceDir, false)
	if err != nil {
		root.Close()
		return nil, zero, options, ErrUnavailable
	}
	workspace.Close()
	return root, key, options, nil
}

func overlaps(a, b string) bool {
	for _, pair := range [][2]string{{a, b}, {b, a}} {
		rel, err := filepath.Rel(pair[0], pair[1])
		if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
			return true
		}
	}
	return false
}

func aclSafe(fd int) bool {
	for _, name := range []string{"system.posix_acl_access", "system.posix_acl_default"} {
		if _, err := unix.Fgetxattr(fd, name, nil); err != unix.ENODATA {
			return false
		}
	}
	return true
}
func checkDirectory(f *os.File, private bool) error { return checkDirectoryFD(int(f.Fd()), private) }
func checkDirectoryFD(fd int, private bool) error {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFDIR || st.Mode&0022 != 0 || !aclSafe(fd) {
		return ErrUnavailable
	}
	if private && (st.Uid != uint32(os.Geteuid()) || st.Mode&07777 != 0700) {
		return ErrUnavailable
	}
	if !private && st.Uid != 0 && st.Uid != uint32(os.Geteuid()) {
		return ErrUnavailable
	}
	return nil
}
func openTrustedDirectory(path string, finalPrivate bool) (*os.File, error) {
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	if checkDirectoryFD(fd, false) != nil {
		unix.Close(fd)
		return nil, ErrUnavailable
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			unix.Close(fd)
			return nil, ErrUnavailable
		}
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		unix.Close(fd)
		if err != nil {
			return nil, err
		}
		fd = next
		if checkDirectoryFD(fd, finalPrivate && i == len(parts)-1) != nil {
			unix.Close(fd)
			return nil, ErrUnavailable
		}
	}
	return os.NewFile(uintptr(fd), path), nil
}
func openPrivateDirectory(path string) (*os.File, error) { return openTrustedDirectory(path, true) }

func readKey(path string) ([32]byte, error) {
	var key [32]byte
	parent, err := openPrivateDirectory(filepath.Dir(path))
	if err != nil {
		return key, err
	}
	defer parent.Close()
	name := filepath.Base(path)
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return key, err
	}
	f := os.NewFile(uintptr(fd), "snapshot history key")
	defer f.Close()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !safeFile(&before) || !aclSafe(fd) {
		return key, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(data) != len(key) || unix.Fstat(fd, &after) != nil || !safeFile(&after) || before.Dev != after.Dev || before.Ino != after.Ino || before.Size != after.Size || before.Mtim != after.Mtim || !aclSafe(fd) {
		return key, ErrUnavailable
	}
	copy(key[:], data)
	return key, nil
}
func safeFile(st *unix.Stat_t) bool {
	return st.Mode&unix.S_IFMT == unix.S_IFREG && st.Mode&07777 == 0600 && st.Uid == uint32(os.Geteuid()) && st.Nlink == 1
}

func (s *store) check() error {
	if s.closed || s.failed || checkDirectory(s.root, true) != nil {
		return ErrUnavailable
	}
	current, err := openPrivateDirectory(s.rootPath)
	if err != nil {
		return ErrUnavailable
	}
	defer current.Close()
	var held, now unix.Stat_t
	if unix.Fstat(int(s.root.Fd()), &held) != nil || unix.Fstat(int(current.Fd()), &now) != nil || held.Dev != now.Dev || held.Ino != now.Ino {
		return ErrUnavailable
	}
	return nil
}

func directoryNames(root *os.File) ([]string, error) {
	fd, err := unix.Openat(int(root.Fd()), ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "snapshot history directory")
	defer f.Close()
	names := make([]string, 0, directoryBatchEntries)
	for {
		batch, err := f.Readdirnames(directoryBatchEntries)
		if len(batch) > maxArchiveEntries-len(names) {
			return nil, ErrUnavailable
		}
		names = append(names, batch...)
		if errors.Is(err, io.EOF) {
			return names, nil
		}
		if err != nil {
			return nil, err
		}
		if len(batch) == 0 {
			return nil, ErrUnavailable
		}
	}
}

func canonicalHex(s string, n int) bool {
	if len(s) != n*2 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && hex.EncodeToString(b) == s
}

func (s *store) sealedSize(name string) (int64, error) {
	fd, err := unix.Openat(int(s.root.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return 0, ErrUnavailable
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !safeFile(&st) || !aclSafe(fd) || st.Size < 0 || st.Size > maxObjectCiphertextBytes {
		return 0, ErrUnavailable
	}
	return st.Size, nil
}

func (s *store) readFile(name string, limit int64) ([]byte, error) {
	fd, err := unix.Openat(int(s.root.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if err == unix.ENOENT {
			return nil, os.ErrNotExist
		}
		return nil, ErrUnavailable
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var before, after unix.Stat_t
	if unix.Fstat(fd, &before) != nil || !safeFile(&before) || !aclSafe(fd) || before.Size > limit {
		return nil, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(data)) > limit || unix.Fstat(fd, &after) != nil || !safeFile(&after) || before.Dev != after.Dev || before.Ino != after.Ino || before.Size != after.Size || before.Mtim != after.Mtim || !aclSafe(fd) {
		return nil, ErrUnavailable
	}
	return data, nil
}

func derive(key [32]byte, storeID [32]byte, id ObjectID, kind string) ([]byte, error) {
	info := append([]byte("brine.snapshot-history/aes-256-gcm/"+kind+"/v1\x00"), storeID[:]...)
	info = append(info, id[:]...)
	out := make([]byte, 32)
	_, err := io.ReadFull(hkdf.New(sha256.New, key[:], nil, info), out)
	return out, err
}
func seal(key [32]byte, storeID [32]byte, id ObjectID, kind string, plain []byte) ([]byte, error) {
	material, err := derive(key, storeID, id, kind)
	if err != nil {
		return nil, err
	}
	defer clear(material)
	block, err := aes.NewCipher(material)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	aad := append([]byte("brine.snapshot-history/aad/"+kind+"/v1\x00"), storeID[:]...)
	aad = append(aad, id[:]...)
	out := append([]byte{'B', 'S', 'H', '1', formatVersion}, nonce...)
	return g.Seal(out, nonce, plain, aad), nil
}
func openSealed(key [32]byte, storeID [32]byte, id ObjectID, kind string, data []byte) ([]byte, error) {
	material, err := derive(key, storeID, id, kind)
	if err != nil {
		return nil, err
	}
	defer clear(material)
	block, err := aes.NewCipher(material)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(block)
	if err != nil || len(data) < 5+g.NonceSize()+g.Overhead() || !bytes.Equal(data[:4], []byte("BSH1")) || data[4] != formatVersion {
		return nil, ErrUnavailable
	}
	aad := append([]byte("brine.snapshot-history/aad/"+kind+"/v1\x00"), storeID[:]...)
	aad = append(aad, id[:]...)
	return g.Open(nil, data[5:5+g.NonceSize()], data[5+g.NonceSize():], aad)
}
func clear(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func writeNoClobber(root *os.File, name string, data []byte) error {
	return writeWithPendingPrefix(root, name, data, pendingPrefix)
}

func writeWithPendingPrefix(root *os.File, name string, data []byte, pending string) error {
	var random [16]byte
	if _, err := io.ReadFull(rand.Reader, random[:]); err != nil {
		return ErrUnavailable
	}
	temp := pending + hex.EncodeToString(random[:])
	fd, err := unix.Openat(int(root.Fd()), temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return ErrUnavailable
	}
	f := os.NewFile(uintptr(fd), temp)
	defer f.Close()
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || !safeFile(&st) || !aclSafe(fd) {
		return ErrUnavailable
	}
	if _, err := f.Write(data); err != nil {
		return ErrUnavailable
	}
	if testFault != nil {
		if err := testFault("before-file-sync"); err != nil {
			return ErrUnavailable
		}
	}
	if err := f.Sync(); err != nil {
		return ErrUnavailable
	}
	if err := f.Close(); err != nil {
		return ErrUnavailable
	}
	if testFault != nil {
		if err := testFault("before-rename"); err != nil {
			return ErrUnavailable
		}
	}
	// renameat2(RENAME_NOREPLACE) is the only publication primitive accepted by
	// v1. It moves one name atomically, avoiding a crash window with two links.
	// ENOSYS/EINVAL/EOPNOTSUPP/EXDEV and every other unsupported filesystem or
	// syscall result fail closed; there is intentionally no link/unlink fallback.
	if err := unix.Renameat2(int(root.Fd()), temp, int(root.Fd()), name, unix.RENAME_NOREPLACE); err != nil {
		if err == unix.EEXIST {
			return ErrExists
		}
		return ErrUnavailable
	}
	if testFault != nil {
		if err := testFault("after-rename-before-directory-sync"); err != nil {
			return ErrIndeterminate
		}
	}
	if testDirectorySync != nil {
		if err := testDirectorySync(int(root.Fd())); err != nil {
			return ErrIndeterminate
		}
	} else if err := unix.Fsync(int(root.Fd())); err != nil {
		return ErrIndeterminate
	}
	return nil
}
func (s *store) close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	clear(s.key[:])
	err := s.root.Close()
	return err
}
