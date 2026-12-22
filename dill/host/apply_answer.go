package host

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// transport reports an error that is not an answer of the engine: the
// connection failed, was cut or never was made.
func transport(err error) bool {
	if err == nil {
		return false
	}
	var urlErr *url.Error
	var netErr net.Error
	switch {
	case errors.As(err, &urlErr), errors.As(err, &netErr),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE),
		errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ENOENT):
		return true
	}
	text := err.Error()
	return strings.Contains(text, "Cannot connect to the Docker daemon") || strings.Contains(text, "connection refused") ||
		strings.Contains(text, "unexpected EOF") || strings.Contains(text, "connection reset")
}

// answered reports an error the engine replied with. A change that ended in a
// transport error or in its own deadline had no answer: whether it happened is
// not known.
func answered(err error) bool {
	return err != nil && !transport(err) && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled)
}

// retried repeats a read the engine did not answer, until the context ends: a
// restart of the engine in the middle of a wait is not an outcome yet. Before
// the first change a failed read ends the request at once.
func retried[T any](a *applyRun, ctx context.Context, read func() (T, error)) (T, error) {
	for {
		v, err := read()
		if err == nil || !transport(err) || ctx.Err() != nil || !a.mayRetry() {
			return v, err
		}
		select {
		case <-ctx.Done():
			return v, err
		case <-time.After(readRetryInterval):
		}
	}
}

// mayRetry says whether a read that was not answered may be tried again: only
// once the request runs, and only until the request's timeout has passed since
// it started, whatever context the read was made on.
func (a *applyRun) mayRetry() bool {
	var ok bool
	a.with(func() { ok = a.started && time.Now().Before(a.readUntil) })
	return ok
}
