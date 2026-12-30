// Package cache answers requests for public files from one disk, and downloads
// each file once from the site it belongs to. Every request names the checksum
// it expects, and nobody ever gets other bytes.
package cache

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/qumine/cache/digest"
	"github.com/qumine/cache/source"
	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

const (
	// DigestHeader names the checksum a request expects, as sha256:<hex>.
	DigestHeader = "X-Expected-Digest"
	// ResultHeader says HIT for a file that was there, and MISS for one that
	// was downloaded for this request.
	ResultHeader = "X-Cache"
	// ReasonHeader says in one word why there is no file.
	ReasonHeader = "X-Cache-Reason"
)

// Options are what a Cache is made of.
type Options struct {
	Table    *source.Table
	Store    *store.Store
	Upstream *upstream.Client
	Limits   Limits
	Metrics  *Metrics // nil records nothing
	Log      *slog.Logger
}

// A Cache is the HTTP handler.
type Cache struct {
	table    *source.Table
	store    *store.Store
	upstream *upstream.Client
	metrics  *Metrics
	log      *slog.Logger
	fills    *fills
	gate     *gate
}

// New returns the handler of a cache.
func New(o Options) *Cache {
	if o.Metrics == nil {
		o.Metrics = NewMetrics(o.Store)
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Cache{table: o.Table, store: o.Store, upstream: o.Upstream, metrics: o.Metrics, log: o.Log,
		fills: newFills(o.Limits), gate: newGate(o.Limits)}
}

// answer is why a request gets no file: the status and a word for ReasonHeader.
type answer struct {
	status int
	reason string
	text   string
}

var (
	notOurs     = answer{http.StatusNotFound, "not-a-source", "This address isn't in a source of this cache."}
	blocked     = answer{http.StatusGone, "blocked", "The administrator of this cache blocked this file."}
	notCached   = answer{http.StatusGatewayTimeout, "not-cached", "The file isn't in the cache."}
	busy        = answer{http.StatusServiceUnavailable, "busy", "The cache has too much to do. Download the file from its site."}
	noRoom      = answer{http.StatusServiceUnavailable, "no-room", "The cache has no room for the file. Download it from its site."}
	mismatch    = answer{http.StatusBadGateway, "mismatch", "The site's file doesn't match the expected checksum."}
	notFound    = answer{http.StatusBadGateway, "not-found", "The site doesn't have the file."}
	tooLarge    = answer{http.StatusBadGateway, "too-large", "The file is larger than its source allows."}
	unavailable = answer{http.StatusBadGateway, "unavailable", "The file can't be downloaded from its site now."}
)

func (c *Cache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "Use GET or HEAD.", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.RequestURI() == "/healthz" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// RequestURI is the target as it was sent. A query or anything else that a
	// source's address can't have finds nothing.
	s, address := c.table.Find(r.RequestURI)
	if s == nil {
		c.refuse(w, "", notOurs)
		return
	}
	if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
		c.refuse(w, s.Name, answer{http.StatusBadRequest, "credentials", "Send no credentials. This cache only has public files."})
		return
	}
	d, err := digest.Parse(r.Header.Get(DigestHeader))
	if err == nil {
		err = s.Accepts(address, d)
	}
	if err != nil {
		c.refuse(w, s.Name, answer{http.StatusBadRequest, "digest", fmt.Sprintf("%s: %v.", DigestHeader, err)})
		return
	}
	if c.table.Blocked(d) {
		c.refuse(w, s.Name, blocked)
		return
	}
	client := clientOf(r)
	leave, ok := c.gate.enter(client)
	if !ok {
		c.refuse(w, s.Name, busy)
		return
	}
	defer leave()
	key := store.Key{Source: s.Name, Address: address, Digest: d}
	file, err := c.store.Get(key)
	result := "hit"
	if err != nil {
		if onlyIfCached(r) {
			c.refuse(w, s.Name, notCached)
			return
		}
		result = "miss"
		file, err = c.fetch(r.Context(), s, key, client)
	}
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		if errors.Is(err, store.ErrMismatch) && !s.Vouches(address, d) && c.metrics.expected(key, client) {
			c.log.Warn("several clients expect a checksum that a site's file doesn't match", "source", s.Name, "file", shown(address), "digest", d.String())
		}
		c.refuse(w, s.Name, explain(err))
		return
	}
	defer file.Close()
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("ETag", `"`+d.String()+`"`)
	h.Set("Vary", DigestHeader)
	// A client that has the file already doesn't ask. Conditions would only add
	// answers without a file.
	for _, condition := range []string{"If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since", "If-Range"} {
		r.Header.Del(condition)
	}
	h.Set(ResultHeader, strings.ToUpper(result))
	counted := &countingWriter{ResponseWriter: w}
	http.ServeContent(counted, r, "", time.Time{}, file)
	if counted.status == http.StatusRequestedRangeNotSatisfiable {
		result = "range"
	}
	c.metrics.served(s.Name, result, counted.n)
}

// fetch has the file downloaded, or waits for a download that runs already.
func (c *Cache) fetch(ctx context.Context, s *source.Source, key store.Key, client string) (*store.Reader, error) {
	f, err := c.fills.join(key, client, func(ctx context.Context, spend func(int64) error) error {
		return c.fill(ctx, s, key, spend)
	})
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-f.done:
	}
	if f.err != nil {
		return nil, f.err
	}
	return c.store.Get(key)
}

func explain(err error) answer {
	for _, e := range []struct {
		err error
		answer
	}{
		{errBusy, busy}, {store.ErrNoRoom, noRoom}, {store.ErrMismatch, mismatch},
		{upstream.ErrNotFound, notFound}, {upstream.ErrTooLarge, tooLarge},
	} {
		if errors.Is(err, e.err) {
			return e.answer
		}
	}
	return unavailable
}

func (c *Cache) refuse(w http.ResponseWriter, source string, a answer) {
	h := w.Header()
	h.Set(ReasonHeader, a.reason)
	h.Set("Cache-Control", "no-store")
	if a.status == http.StatusServiceUnavailable {
		h.Set("Retry-After", "30")
	}
	c.metrics.served(source, a.reason, 0)
	http.Error(w, a.text, a.status)
}

func onlyIfCached(r *http.Request) bool {
	for _, v := range r.Header.Values("Cache-Control") {
		for part := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), "only-if-cached") {
				return true
			}
		}
	}
	return false
}

// clientOf names who asks, by the address of the connection. No header can
// change it.
func clientOf(r *http.Request) string {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return "unknown"
	}
	return ap.Addr().Unmap().WithZone("").String()
}

type countingWriter struct {
	http.ResponseWriter
	n      int64
	status int
}

func (w *countingWriter) WriteHeader(status int) {
	if w.status = status; status == http.StatusRequestedRangeNotSatisfiable {
		w.Header().Set(ReasonHeader, "range")
		w.Header().Del(ResultHeader)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.n += int64(n)
	return n, err
}

// ReadFrom keeps the system's fast way from a file to a connection.
func (w *countingWriter) ReadFrom(r io.Reader) (int64, error) {
	n, err := io.Copy(w.ResponseWriter, r)
	w.n += n
	return n, err
}

func (w *countingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
