package history

// A history is given to Git with the smart protocol, to read only. Git's own
// upload-pack speaks it, with one request at a time. Nothing that a client takes
// its time over happens while a repository is held: a request is read before,
// and the answer is written to a file that is sent afterwards.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/umayr/brine/internal/store"
)

var (
	// ErrNoHistory means no version of a stack is kept.
	ErrNoHistory = errors.New("no version of the stack is kept")
	// ErrGone means a commit was asked for that main does not reach, or no longer.
	ErrGone = errors.New("the version asked for is not kept")
	// ErrNotFetch means a request is not one that a fetch makes.
	ErrNotFetch = errors.New("not a request of a fetch")
	// ErrTooBig means the answer to a fetch is more than Brine sends.
	ErrTooBig = errors.New("the history is too big to send")
)

// maxFetch bounds the file that the answer to one fetch is written to.
const maxFetch = 256 << 20

// Advertise is what a client that speaks protocol is told first. See
// git.Runner.UploadPack for protocol.
func (h *History) Advertise(ctx context.Context, stack *store.Stack, protocol string) ([]byte, error) {
	var out bytes.Buffer
	err := h.served(ctx, stack, func(ctx context.Context, r *repository) error {
		return h.git.UploadPack(ctx, r.dir, r.lock, protocol, true, nil, &out)
	})
	return out.Bytes(), err
}

// Fetch answers a request of a fetch. The answer is in a file that has no name,
// read from its start; the caller closes it.
func (h *History) Fetch(ctx context.Context, stack *store.Stack, protocol string, request []byte) (*os.File, error) {
	wanted, err := wants(request)
	if err != nil {
		return nil, err
	}
	var answer *os.File
	err = h.served(ctx, stack, func(ctx context.Context, r *repository) error {
		// upload-pack gives a client that speaks protocol 2 any commit it has, also
		// one that a write which was cut off has left.
		if err := r.reaches(ctx, wanted); err != nil {
			return err
		}
		f, err := os.CreateTemp(h.dir, "fetch-*")
		if err != nil {
			return err
		}
		out := &bounded{w: f, left: maxFetch}
		err = os.Remove(f.Name())
		if err == nil {
			err = h.git.UploadPack(ctx, r.dir, r.lock, protocol, false, bytes.NewReader(request), out)
		}
		if out.over {
			err = ErrTooBig
		}
		if err == nil {
			_, err = f.Seek(0, io.SeekStart)
		}
		if err != nil {
			_ = f.Close()
			return err
		}
		answer = f
		return nil
	})
	return answer, err
}

// served holds a stack's repository to read it for a client.
func (h *History) served(ctx context.Context, stack *store.Stack, do func(context.Context, *repository) error) error {
	// A lock that readers share never waits for a writer to have its turn, and
	// clients decide how often they read.
	for h.writers.Load() > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return h.locked(ctx, stack, unix.LOCK_SH, func(ctx context.Context, r *repository) error {
		if r.dir == "" {
			return ErrNoHistory
		}
		if _, err := os.Stat(r.dir); errors.Is(err, fs.ErrNotExist) {
			return ErrNoHistory
		}
		return do(ctx, r)
	})
}

// reaches says that the newest version has every one of commits.
func (r *repository) reaches(ctx context.Context, commits []string) error {
	if len(commits) == 0 {
		return nil
	}
	records, err := r.records(ctx)
	if err != nil {
		return err
	}
	out, err := r.read(ctx, nil, "rev-list", records[len(records)-1].Commit)
	if err != nil {
		return err
	}
	on := map[string]bool{}
	for _, id := range strings.Fields(string(out)) {
		on[id] = true
	}
	for _, id := range commits {
		if !on[id] {
			return ErrGone
		}
	}
	return nil
}

// wants reads a request of a fetch, which is made of pkt-lines, for the commits
// it asks for.
func wants(request []byte) (commits []string, err error) {
	for len(request) > 0 {
		if len(request) < 4 {
			return nil, ErrNotFetch
		}
		size, err := strconv.ParseUint(string(request[:4]), 16, 32)
		if err != nil || size == 3 || size > uint64(len(request)) {
			return nil, ErrNotFetch
		}
		if size < 4 { // a flush or a delimiter, which holds nothing
			request = request[4:]
			continue
		}
		line := string(bytes.TrimSuffix(request[4:size], []byte("\n")))
		request = request[size:]
		if command, ok := strings.CutPrefix(line, "command="); ok && command != "ls-refs" && command != "fetch" {
			return nil, ErrNotFetch
		}
		if strings.HasPrefix(line, "want-ref ") {
			return nil, ErrNotFetch
		}
		if rest, ok := strings.CutPrefix(line, "want "); ok {
			id, _, _ := strings.Cut(rest, " ")
			commits = append(commits, id)
		}
	}
	return commits, nil
}

// bounded stops writing after left bytes.
type bounded struct {
	w    io.Writer
	left int
	over bool
}

func (b *bounded) Write(p []byte) (int, error) {
	if len(p) > b.left {
		b.over = true
		return 0, ErrTooBig
	}
	b.left -= len(p)
	return b.w.Write(p)
}
