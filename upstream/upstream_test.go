package upstream

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qumine/cache/source"
)

func TestPublic(t *testing.T) {
	deny := []netip.Prefix{netip.MustParsePrefix("8.8.0.0/16")}
	for a, want := range map[string]bool{
		"1.1.1.1": true, "2606:4700::1111": true, "::ffff:1.1.1.1": true,
		"8.8.8.8": false, "::ffff:8.8.8.8": false,
		"127.0.0.1": false, "10.0.0.1": false, "172.16.0.1": false, "192.168.1.1": false, "100.64.0.1": false, "169.254.169.254": false,
		"0.0.0.0": false, "224.0.0.1": false, "255.255.255.255": false, "240.0.0.1": false, "198.18.0.1": false,
		"::1": false, "::": false, "fe80::1": false, "fe80::1%eth0": false, "fd00::1": false, "ff02::1": false,
		"::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2002:a00:1::": false, "::a00:1": false,
	} {
		if got := Public(netip.MustParseAddr(a), deny); got != want {
			t.Errorf("Public(%s) = %v", a, got)
		}
	}
}

// The real dialer refuses an address that isn't public, also behind a name.
func TestDialsPublicAddressesOnly(t *testing.T) {
	s := &source.Source{Name: "x", MaxFile: 10}
	for _, address := range []string{"https://127.0.0.1/x", "https://localhost/x", "https://[::1]/x"} {
		if _, _, err := New(Config{}).Open(t.Context(), s, address, nothing); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// site answers for every host name.
func site(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return New(Config{UserAgent: "test/1", RootCAs: roots, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
	}})
}

func nothing(int64) error { return nil }

func files(t *testing.T) *source.Source {
	t.Helper()
	tab, err := source.Load([]byte("sources:\n- {name: x, urls: ['https://example.com/f/'], redirects: [cdn.example.com], digests: [sha256], pool: tools, maxFile: 8}"))
	if err != nil {
		t.Fatal(err)
	}
	return tab.Source("x")
}

func TestOpen(t *testing.T) {
	c := site(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Referer") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Accept-Encoding") != "" || r.UserAgent() != "test/1" {
			t.Errorf("sent %v", r.Header)
		}
		to := func(u string) { http.Redirect(w, r, u, http.StatusFound) }
		switch r.Host + r.URL.Path {
		case "example.com/f/ok", "cdn.example.com/signed":
			_, _ = io.WriteString(w, "content")
		case "example.com/f/cdn":
			w.Header().Set("Set-Cookie", "a=b")
			to("https://cdn.example.com/signed?key=x")
		case "example.com/f/elsewhere":
			to("https://example.org/x")
		case "example.com/f/inside":
			to("https://10.0.0.1/x")
		case "example.com/f/plain":
			to("http://cdn.example.com/x")
		case "example.com/f/port":
			to("https://cdn.example.com:8443/x")
		case "example.com/f/loop":
			to("https://example.com/f/loop")
		case "example.com/f/large":
			_, _ = io.WriteString(w, "123456789")
		case "example.com/f/endless":
			for range 5 {
				_, _ = io.WriteString(w, "1234")
				w.(http.Flusher).Flush()
			}
		case "example.com/f/packed":
			w.Header().Set("Content-Encoding", "gzip")
		case "example.com/f/down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	})
	for name, want := range map[string]error{
		"ok": nil, "cdn": nil, "elsewhere": ErrRefused, "inside": ErrRefused, "plain": ErrRefused, "port": ErrRefused, "loop": ErrRefused,
		"large": ErrTooLarge, "endless": ErrTooLarge, "packed": StatusError(200), "down": StatusError(502), "none": ErrNotFound,
	} {
		body, _, err := c.Open(t.Context(), files(t), "https://example.com/f/"+name, nothing)
		var got []byte
		if err == nil {
			got, err = io.ReadAll(body)
			body.Close()
		}
		if !errors.Is(err, want) || want == nil && string(got) != "content" {
			t.Errorf("%s: %q, %v; want %v", name, got, err, want)
		}
	}
}

func TestStalledSite(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		stop := make(chan struct{})
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "8")
			_, _ = io.WriteString(w, "123")
			w.(http.Flusher).Flush()
			<-stop
		}))
		defer close(stop)
		c := New(Config{})
		c.transport = srv.Client().Transport.(*http.Transport)
		start := time.Now()
		body, _, err := c.Open(t.Context(), files(t), "https://example.com/f/x", nothing)
		if err != nil {
			t.Fatal(err)
		}
		defer body.Close()
		if _, err := io.ReadAll(body); err == nil || !strings.Contains(err.Error(), "nothing") || time.Since(start) != stallTime {
			t.Errorf("%v after %s", err, time.Since(start))
		}
	})
}
