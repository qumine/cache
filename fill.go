package cache

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/qumine/cache/source"
	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

// retryAfter are the waits before each further try of a site that has an outage.
var retryAfter = []time.Duration{time.Second, 3 * time.Second}

// fill downloads the file into the store.
func (c *Cache) fill(ctx context.Context, s *source.Source, key store.Key, spend func(int64) error) error {
	var err error
	for try := 0; ; try++ {
		var n int64
		n, err = c.try(ctx, s, key, spend)
		c.metrics.downloaded(s.Name, n, err)
		if err == nil || final(err) || try == len(retryAfter) {
			break
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(retryAfter[try]):
		}
	}
	switch {
	case err == nil:
	case errors.Is(err, store.ErrMismatch):
		// The request can be wrong instead of the site, unless the address
		// itself names the checksum.
		sure := s.Vouches(key.Address, key.Digest)
		c.metrics.mismatched(s.Name, sure)
		c.log.Warn("a site's file doesn't match the expected checksum", "source", s.Name, "file", shown(key.Address), "digest", key.Digest.String(), "confirmed", sure)
	default:
		c.log.Warn("a file can't be downloaded", "source", s.Name, "file", shown(key.Address), "err", err)
	}
	return err
}

// shown is a file's address for the log, which hides whole URLs: a site's own
// errors can hold signed ones.
func shown(address string) string { return strings.TrimPrefix(address, "https://") }

// final reports whether trying again at once is pointless.
func final(err error) bool {
	if status, ok := errors.AsType[upstream.StatusError](err); ok {
		return status < 500 && status != 408 && status != 429
	}
	for _, e := range []error{store.ErrMismatch, store.ErrNoRoom, upstream.ErrNotFound, upstream.ErrRefused, upstream.ErrTooLarge, errBusy, context.DeadlineExceeded} {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

func (c *Cache) try(ctx context.Context, s *source.Source, key store.Key, spend func(int64) error) (int64, error) {
	body, size, err := c.upstream.Open(ctx, s, key.Address)
	if err != nil {
		return 0, err
	}
	defer body.Close()
	if size < 0 {
		size = int64(s.MaxFile)
	}
	draft, err := c.store.Create(key, s.Pool, size)
	if err != nil {
		return 0, err
	}
	defer draft.Abort()
	n, err := io.Copy(meter{draft, spend}, body)
	if err != nil {
		return n, err
	}
	return n, draft.Commit()
}

// meter spends the bytes that pass through it.
type meter struct {
	io.Writer
	spend func(int64) error
}

func (m meter) Write(p []byte) (int, error) {
	n, err := m.Writer.Write(p)
	if err == nil {
		err = m.spend(int64(n))
	}
	return n, err
}
