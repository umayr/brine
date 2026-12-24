package host

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
)

// The commands of a move's helper containers, with GNU tar. The order, the
// numbers and the times in the archive do not depend on the host that reads.
var (
	moveReader = []string{"tar", "--create", "--file=-", "--directory=/data", "--format=posix",
		"--pax-option=delete=atime,delete=ctime", "--sort=name", "--numeric-owner", "--sparse", "--acls",
		"--xattrs", "--xattrs-include=user.*", "--xattrs-include=security.capability", "--blocking-factor=512", "."}
	// It syncs after each GiB, so that a slow disk slows the copy down and does
	// not make its end look stalled.
	moveWriter = []string{"sh", "-c", `tar --extract --file=- --directory=/data --numeric-owner --same-owner --same-permissions --acls ` +
		`--xattrs '--xattrs-include=*' --blocking-factor=512 --checkpoint=4096 '--checkpoint-action=exec=sync -f /data' && sync -f /data`}
	moveReaderCaps = []string{"DAC_READ_SEARCH"}
	moveWriterCaps = []string{"CHOWN", "DAC_OVERRIDE", "FOWNER", "SETFCAP", "FSETID"}
)

var errArchiveCut = errors.New("the archive ends too early")

// countingReader counts what is read through it, and the zeros it ended with.
type countingReader struct {
	r        io.Reader
	n, zeros int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	ends := n - len(bytes.TrimRight(p[:n], "\x00"))
	if ends < n {
		c.zeros = 0
	}
	c.zeros += int64(ends)
	return n, err
}

// archiveSum reads an archive to its end and returns the hash of what it holds:
// each path with its type, owner, mode, time, link, attributes and content. How
// the archive stores a sparse file does not matter, since another file system
// may keep other holes.
func archiveSum(r io.Reader) ([]byte, error) {
	in := &countingReader{r: r}
	archive := tar.NewReader(in)
	sum := &moveSum{Hash: sha256.New()}
	sum.text("dill.move/1")
	for {
		before := in.n
		h, err := archive.Next()
		if err == io.EOF {
			// A stream that stops between two headers reads as an end too. A whole
			// archive has two empty blocks there.
			if in.n-before < 1024 || in.zeros < 1024 {
				return nil, errArchiveCut
			}
			break
		}
		if err == nil {
			err = sum.entry(h, archive)
		}
		switch {
		case errors.Is(err, io.ErrUnexpectedEOF):
			return nil, errArchiveCut
		case errors.Is(err, tar.ErrFieldTooLong):
			return nil, errors.New("a file has more holes or larger attributes than a move can copy")
		case err != nil:
			return nil, err
		}
	}
	rest := make([]byte, 64<<10)
	for {
		n, err := in.Read(rest)
		if !zero(rest[:n]) {
			return nil, errors.New("the archive goes on after its end")
		}
		if err == io.EOF {
			return sum.Sum(nil), nil
		}
		if err != nil {
			return nil, err
		}
	}
}

type moveSum struct{ hash.Hash }

func (s *moveSum) number(n int64) { _ = binary.Write(s, binary.BigEndian, n) }

func (s *moveSum) text(t string) {
	s.number(int64(len(t)))
	_, _ = io.WriteString(s, t)
}

func (s *moveSum) entry(h *tar.Header, content io.Reader) error {
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink, tar.TypeFifo:
	default:
		return fmt.Errorf("the archive has a file of the unknown type %q", h.Typeflag)
	}
	s.text(path.Clean(h.Name))
	s.number(int64(h.Typeflag))
	s.text(h.Linkname)
	for _, n := range []int64{h.Mode & 0o7777, int64(h.Uid), int64(h.Gid), h.ModTime.Unix(), int64(h.ModTime.Nanosecond()), h.Size} {
		s.number(n)
	}
	attributes := slices.DeleteFunc(slices.Sorted(maps.Keys(h.PAXRecords)), func(k string) bool { return !strings.HasPrefix(k, "SCHILY.") })
	s.number(int64(len(attributes)))
	for _, k := range attributes {
		s.text(k)
		s.text(h.PAXRecords[k])
	}
	return s.content(content)
}

const moveBlock = 4096

var zeroBlock [64 << 10]byte

func zero(p []byte) bool { return bytes.Equal(p, zeroBlock[:len(p)]) }

// content adds a file's content, whose length the entry has. A run of empty
// blocks counts as its length, so that hashing a hole costs little.
func (s *moveSum) content(r io.Reader) error {
	buffer := make([]byte, 64<<10)
	var empty int64
	for {
		n, err := io.ReadFull(r, buffer)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return err
		}
		if zero(buffer[:n]) {
			empty += int64(n)
		} else {
			for block := range slices.Chunk(buffer[:n], moveBlock) {
				if zero(block) {
					empty += int64(len(block))
					continue
				}
				s.number(empty)
				_, _ = s.Write(block)
				empty = 0
			}
		}
		if err != nil {
			s.number(empty)
			// ReadFull says the same of a file's end and of a cut archive.
			if _, err := r.Read(buffer[:1]); err != io.EOF {
				return errArchiveCut
			}
			return nil
		}
	}
}
