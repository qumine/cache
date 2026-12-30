// Package upstream downloads files from the sites of the source table, and from
// nowhere else.
package upstream

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"syscall"
	"time"

	"crypto/tls"

	"github.com/qumine/cache/source"
)

// Why a site didn't deliver a file. Anything else is an outage.
var (
	// ErrNotFound is a file the site doesn't have.
	ErrNotFound = errors.New("the site doesn't have the file")
	// ErrRefused is an address or a redirect the rules don't allow.
	ErrRefused = errors.New("the rules don't allow this address")
	// ErrTooLarge is a file larger than its source's largest.
	ErrTooLarge = errors.New("the file is larger than its source allows")
)

// A StatusError is an answer that isn't the file. The site may have it later.
type StatusError int

func (e StatusError) Error() string { return fmt.Sprintf("the site answered %d", int(e)) }

const (
	maxRedirects = 5
	dialTime     = 10 * time.Second
	headerTime   = 30 * time.Second
	// stallTime is how long a site may send nothing.
	stallTime = 30 * time.Second
)

// Config changes how a Client connects. Its zero value is for production.
type Config struct {
	// UserAgent names the cache to sites whose source has none of its own.
	UserAgent string
	// Deny are more addresses never to connect to, besides those that aren't
	// public.
	Deny []netip.Prefix
	// RootCAs replaces the system's, and Dial connects instead of a
	// net.Dialer that refuses addresses that aren't public. For tests.
	RootCAs *x509.CertPool
	Dial    func(ctx context.Context, network, address string) (net.Conn, error)
}

// A Client downloads files. It uses no proxy, no cookies and no credentials.
type Client struct {
	transport *http.Transport
	userAgent string
}

// New returns a client that connects to public addresses only.
func New(cfg Config) *Client {
	dial := cfg.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: dialTime, Control: func(_, address string, _ syscall.RawConn) error {
			// The address of the socket itself, whatever its name resolved to.
			ap, err := netip.ParseAddrPort(address)
			if err != nil {
				return err
			}
			if !Public(ap.Addr(), cfg.Deny) {
				return fmt.Errorf("%w: it isn't public", ErrRefused)
			}
			return nil
		}}).DialContext
	}
	return &Client{userAgent: cfg.UserAgent, transport: &http.Transport{
		Proxy:                 nil,
		DialContext:           dial,
		TLSClientConfig:       &tls.Config{RootCAs: cfg.RootCAs, MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   dialTime,
		ResponseHeaderTimeout: headerTime,
		ForceAttemptHTTP2:     true,
		DisableCompression:    true, // the checksum is of the file as it is
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       time.Minute,
	}}
}

// NewWithTransport returns a client that connects as t does. For tests.
func NewWithTransport(t *http.Transport) *Client { return &Client{transport: t} }

// Open asks for the file at address, which source.Table.Find returned with s. It
// returns the file and its size, or -1 if the site doesn't say. Reading fails
// with ErrTooLarge past the source's largest file, when nothing comes for a
// while, and with the error of count, which hears of all bytes that were read.
func (c *Client) Open(ctx context.Context, s *source.Source, address string, count func(int64) error) (io.ReadCloser, int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		cancel(nil)
		return nil, 0, err
	}
	agent := s.UserAgent
	if agent == "" {
		agent = c.userAgent
	}
	req.Header.Set("User-Agent", agent)
	client := http.Client{Transport: c.transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		// The address before may be one to keep to ourselves.
		r.Header.Del("Referer")
		switch {
		case len(via) > maxRedirects:
			return fmt.Errorf("%w: it redirects too often", ErrRefused)
		case r.URL.Scheme != "https" || r.URL.User != nil || r.URL.Port() != "" || !s.MayRedirect(strings.ToLower(r.URL.Host)):
			return fmt.Errorf("%w: %s redirects to a host that isn't in its list", ErrRefused, s.Name)
		}
		return nil
	}}
	resp, err := client.Do(req)
	if err != nil {
		cancel(nil)
		return nil, 0, err
	}
	fail := func(err error) (io.ReadCloser, int64, error) {
		resp.Body.Close()
		cancel(nil)
		return nil, 0, err
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return fail(ErrNotFound)
	case resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "":
		return fail(StatusError(resp.StatusCode))
	case resp.ContentLength > int64(s.MaxFile):
		return fail(ErrTooLarge)
	}
	b := &body{r: resp.Body, left: int64(s.MaxFile), count: count, cancel: cancel}
	b.stall = time.AfterFunc(stallTime, func() { cancel(errStalled) })
	b.cause = func() error { return context.Cause(ctx) }
	return b, resp.ContentLength, nil
}

var errStalled = fmt.Errorf("the site sent nothing for %s", stallTime)

type body struct {
	r      io.ReadCloser
	left   int64
	count  func(int64) error
	stall  *time.Timer
	cancel context.CancelCauseFunc
	cause  func() error
}

func (b *body) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	b.stall.Reset(stallTime)
	if n > 0 {
		if err := b.count(int64(n)); err != nil {
			return 0, err
		}
	}
	if b.left -= int64(n); b.left < 0 {
		return 0, ErrTooLarge
	}
	if err != nil && !errors.Is(err, io.EOF) {
		if cause := b.cause(); cause != nil {
			err = cause
		}
	}
	return n, err
}

func (b *body) Close() error {
	b.stall.Stop()
	err := b.r.Close()
	b.cancel(nil)
	return err
}

// special are ranges that netip has no name for and that aren't sites on the
// internet, or that carry another address inside.
var special = func() (out []netip.Prefix) {
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
		"::/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fec0::/10",
	} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

// Public reports whether a site on the internet can have the address, and it
// isn't in one of the ranges of deny.
func Public(a netip.Addr, deny []netip.Prefix) bool {
	a = a.Unmap().WithZone("")
	if !a.IsValid() || !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, list := range [][]netip.Prefix{special, deny} {
		for _, p := range list {
			if p.Contains(a) {
				return false
			}
		}
	}
	return true
}
