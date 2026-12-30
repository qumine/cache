package cache

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/qumine/cache/digest"
	"github.com/qumine/cache/source"
	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

const rules = `
pools: {software: {size: 64}, tools: {size: 1Ki}}
sources:
- {name: site, urls: ['https://www.example.com/a/'], digests: [sha256], pool: tools, maxFile: 32}
- {name: small, urls: ['https://www.example.com/s/'], digests: [sha256], pool: software, maxFile: 64}
- {name: closed, off: true, urls: ['https://www.example.com/c/'], digests: [sha256], pool: tools, maxFile: 32}
disable: [mojang, bedrock, forge, papermc, purpur, leaf, fabric, quilt, neoforge, pumpkin, geyser, bluemap, lwjgl3ify]
`

// The built-in sources need larger pools than these tests want.
func small(t *testing.T, extra string) *source.Table {
	t.Helper()
	config := rules + extra
	for _, name := range []string{"mojang", "bedrock", "forge", "papermc", "purpur", "leaf", "fabric", "quilt", "neoforge", "pumpkin", "geyser", "bluemap", "lwjgl3ify"} {
		config = strings.Replace(config, "\ndisable:", "\n- {name: "+name+", urls: ['https://off.example/'], digests: [sha256], pool: tools, maxFile: 1}\ndisable:", 1)
	}
	tab, err := source.Load([]byte(config))
	if err != nil {
		t.Fatal(err)
	}
	return tab
}

func sum(content string) string {
	s := sha256.Sum256([]byte(content))
	return "sha256:" + hex.EncodeToString(s[:])
}

type fixture struct {
	*Cache
	dir   string
	calls atomic.Int32
	free  *atomic.Int64 // of the disk
}

func newFixture(t *testing.T, dir, extra string, limits Limits, dial func(context.Context, string, string) (net.Conn, error), roots *x509.CertPool) *fixture {
	t.Helper()
	tab := small(t, extra)
	pools := map[string]store.Pool{}
	for name, p := range tab.Pools {
		pools[name] = store.Pool{Size: int64(p.Size)}
	}
	free := new(atomic.Int64)
	free.Store(1 << 30)
	s, err := store.Open(store.Config{Dir: dir, Pools: pools, Free: func() (int64, error) { return free.Load(), nil }, Pool: func(k store.Key, _ int64) (string, bool) {
		s := tab.Source(k.Source)
		return s.Pool, !s.Off && !tab.Blocked(k.Digest)
	}})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{dir: dir, free: free, Cache: New(Options{Table: tab, Store: s, Limits: limits, Upstream: upstream.New(upstream.Config{Dial: dial, RootCAs: roots})})}
}

func (f *fixture) ask(ctx context.Context, path, digest, client string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	r.RemoteAddr = client + ":1234"
	if digest != "" {
		r.Header.Set(DigestHeader, digest)
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, r)
	return w
}

// serve starts a site that answers for every host, and a cache that uses it.
func serve(t *testing.T, extra string, h http.HandlerFunc) *fixture {
	t.Helper()
	var f *fixture
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.calls.Add(1); h(w, r) }))
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	// The certificate is for example.com and its names.
	f = newFixture(t, t.TempDir(), extra, Limits{}, func(ctx context.Context, network, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, network, srv.Listener.Addr().String())
	}, roots)
	return f
}

func TestServesOneCheckedCopy(t *testing.T) {
	f := serve(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "content") })
	var wg sync.WaitGroup
	var hits, misses atomic.Int32
	for range 20 {
		wg.Go(func() {
			w := f.ask(t.Context(), "/www.example.com/a/x.jar", sum("content"), "10.0.0.1")
			if w.Code != 200 || w.Body.String() != "content" {
				t.Errorf("%d %q", w.Code, w.Body)
			}
			if w.Header().Get(ResultHeader) == "HIT" {
				hits.Add(1)
			} else {
				misses.Add(1)
			}
		})
	}
	wg.Wait()
	if f.calls.Load() != 1 || misses.Load() == 0 {
		t.Errorf("the site was asked %d times for %d misses", f.calls.Load(), misses.Load())
	}
	w := f.ask(t.Context(), "/www.example.com/a/x.jar", sum("content"), "10.0.0.2", "Range", "bytes=0-0", "Cache-Control", "only-if-cached")
	if w.Code != http.StatusPartialContent || w.Body.String() != "c" || w.Header().Get(ResultHeader) != "HIT" {
		t.Errorf("a part of a cached file: %d %q", w.Code, w.Body)
	}
	if got := testutil.ToFloat64(f.metrics.fetched.WithLabelValues("site")); got != 7 {
		t.Errorf("%v bytes were downloaded", got)
	}
}

// Whatever isn't exactly an allowed request never reaches a site.
func TestRefusesWithoutAsking(t *testing.T) {
	f := serve(t, "blocked: ['"+sum("bad")+"']\n", func(http.ResponseWriter, *http.Request) {})
	const file = "/www.example.com/a/x.jar"
	for _, tt := range []struct {
		name, path, digest string
		header             []string
		status             int
		reason             string
	}{
		{"another host", "/other.example/a/x.jar", sum("x"), nil, 404, "not-a-source"},
		{"another path", "/www.example.com/b/x.jar", sum("x"), nil, 404, "not-a-source"},
		{"a source that is off", "/www.example.com/c/x.jar", sum("x"), nil, 404, "not-a-source"},
		{"a query", file + "?token=x", sum("x"), nil, 404, "not-a-source"},
		{"no checksum", file, "", nil, 400, "digest"},
		{"half a checksum", file, "sha256:abc", nil, 400, "digest"},
		{"a checksum the source doesn't use", file, "sha1:" + strings.Repeat("a", 40), nil, 400, "digest"},
		{"credentials", file, sum("x"), []string{"Authorization", "Bearer x"}, 400, "credentials"},
		{"a cookie", file, sum("x"), []string{"Cookie", "a=b"}, 400, "credentials"},
		{"a blocked file", file, sum("bad"), nil, 410, "blocked"},
		{"only from the cache", file, sum("x"), []string{"Cache-Control", "max-age=0, only-if-cached"}, 504, "not-cached"},
	} {
		w := f.ask(t.Context(), tt.path, tt.digest, "10.0.0.1", tt.header...)
		if w.Code != tt.status || w.Header().Get(ReasonHeader) != tt.reason {
			t.Errorf("%s: %d %s", tt.name, w.Code, w.Header().Get(ReasonHeader))
		}
	}
	w := httptest.NewRecorder()
	f.ServeHTTP(w, httptest.NewRequest(http.MethodPost, file, nil))
	if w.Code != http.StatusMethodNotAllowed || f.calls.Load() != 0 {
		t.Errorf("POST: %d, and the site was asked %d times", w.Code, f.calls.Load())
	}
}

// A site that delivers something else can't harm anyone, and a client that
// expects something else can't harm others.
func TestWrongFiles(t *testing.T) {
	good := "content"
	f := serve(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, good) })
	const file = "/www.example.com/a/x.jar"
	for i, client := range []string{"10.0.0.1", "10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"} {
		w := f.ask(t.Context(), file, sum("expected"), client)
		if w.Code != 502 || w.Header().Get(ReasonHeader) != "mismatch" || strings.Contains(w.Body.String(), good) {
			t.Fatalf("request %d: %d %q", i, w.Code, w.Body)
		}
	}
	if f.calls.Load() != 1 {
		t.Errorf("a wrong file was downloaded %d times", f.calls.Load())
	}
	// The third client made it the site's fault, once.
	if doubted, sure := testutil.ToFloat64(f.metrics.mismatches.WithLabelValues("site", "false")), testutil.ToFloat64(f.metrics.mismatches.WithLabelValues("site", "true")); doubted != 1 || sure != 1 {
		t.Errorf("mismatches: %v doubted, %v confirmed", doubted, sure)
	}
	if w := f.ask(t.Context(), file, sum(good), "10.0.0.5"); w.Code != 200 || w.Body.String() != good {
		t.Errorf("a wrong request blocks the right one: %d", w.Code)
	}
	if w := f.ask(t.Context(), "/www.example.com/a/other.jar", sum(good), "10.0.0.5"); w.Code != 200 || f.calls.Load() != 3 {
		t.Errorf("the same bytes at another address: %d after %d downloads", w.Code, f.calls.Load())
	}
}

func TestFailures(t *testing.T) {
	f := serve(t, "", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a/missing":
			http.NotFound(w, r)
		case "/a/forbidden":
			w.WriteHeader(http.StatusForbidden)
		case "/a/large":
			_, _ = io.WriteString(w, strings.Repeat("x", 33))
		}
	})
	for name, reason := range map[string]string{"missing": "not-found", "forbidden": "unavailable", "large": "too-large"} {
		if w := f.ask(t.Context(), "/www.example.com/a/"+name, sum("x"), "10.0.0.1"); w.Code != 502 || w.Header().Get(ReasonHeader) != reason {
			t.Errorf("%s: %d %s", name, w.Code, w.Header().Get(ReasonHeader))
		}
	}
	if f.calls.Load() != 3 {
		t.Errorf("the site was asked %d times", f.calls.Load())
	}
}

// bubble runs a cache and its site inside a synctest bubble.
// site returns the site's handler: what it waits for must belong to the bubble.
func bubble(t *testing.T, limits Limits, site func(respond <-chan struct{}) http.HandlerFunc, test func(t *testing.T, f *fixture, respond chan struct{})) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		var f *fixture
		respond := make(chan struct{})
		h := site(respond)
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.calls.Add(1); h(w, r) }))
		f = newFixture(t, dir, "", limits, nil, nil)
		f.upstream = upstream.NewWithTransport(srv.Client().Transport.(*http.Transport))
		test(t, f, respond)
	})
}

// An outage of a moment is waited out, and a longer one ends in an answer.
func TestOutage(t *testing.T) {
	var up atomic.Bool
	bubble(t, Limits{}, func(<-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if !up.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = io.WriteString(w, "content")
		}
	}, func(t *testing.T, f *fixture, _ chan struct{}) {
		start := time.Now()
		if w := f.ask(t.Context(), "/www.example.com/a/x", sum("content"), "10.0.0.1"); w.Code != 502 || f.calls.Load() != 3 || time.Since(start) != 4*time.Second {
			t.Errorf("an outage: %d after %d tries and %s", w.Code, f.calls.Load(), time.Since(start))
		}
		time.AfterFunc(2*time.Second, func() { up.Store(true) })
		if w := f.ask(t.Context(), "/www.example.com/a/x", sum("content"), "10.0.0.1"); w.Code != 200 {
			t.Errorf("after a short outage: %d", w.Code)
		}
	})
}

// A download goes on for the others, and for later, when who started it leaves.
func TestDownloadOutlivesItsRequest(t *testing.T) {
	bubble(t, Limits{}, func(respond <-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			<-respond
			_, _ = io.WriteString(w, "content")
		}
	}, func(t *testing.T, f *fixture, respond chan struct{}) {
		first, leave := context.WithCancel(t.Context())
		codes := make(chan int, 2)
		go func() { codes <- f.ask(first, "/www.example.com/a/x", sum("content"), "10.0.0.1").Code }()
		synctest.Wait()
		go func() { codes <- f.ask(t.Context(), "/www.example.com/a/x", sum("content"), "10.0.0.2").Code }()
		synctest.Wait()
		leave()
		<-codes
		close(respond)
		if code := <-codes; code != 200 || f.calls.Load() != 1 {
			t.Errorf("who still waits gets %d after %d downloads", code, f.calls.Load())
		}
	})
}

// One client can't take the cache away from another, whatever it asks for: the
// other's downloads run while all of the first one's stand still.
func TestFlood(t *testing.T) {
	limits := DefaultLimits
	bubble(t, limits, func(respond <-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/a/slow") {
				<-respond
			}
			_, _ = io.WriteString(w, "content")
		}
	}, func(t *testing.T, f *fixture, respond chan struct{}) {
		codes := make(chan int, 100)
		for i := range 100 {
			go func() {
				codes <- f.ask(t.Context(), fmt.Sprintf("/www.example.com/a/slow-%d", i), sum("content"), "10.0.0.1").Code
			}()
		}
		synctest.Wait()
		if n := len(codes); n != 100-limits.ClientDownloads {
			t.Errorf("%d of 100 requests were sent away at once", n)
		}
		for i := range 20 {
			start := time.Now()
			if w := f.ask(t.Context(), fmt.Sprintf("/www.example.com/a/fast-%d", i), sum("content"), "10.0.0.2"); w.Code != 200 || time.Since(start) != 0 {
				t.Fatalf("another client gets %d after %s", w.Code, time.Since(start))
			}
		}
		close(respond)
		synctest.Wait()
		got := map[int]int{}
		for range 100 {
			got[<-codes]++
		}
		if got[200] != limits.ClientDownloads || got[503] != 100-limits.ClientDownloads {
			t.Errorf("the flood got %v", got)
		}
		if f.gate.all != 0 || len(f.gate.clients) != 0 || len(f.fills.clients) != 0 || len(f.fills.running) != 0 {
			t.Error("something is still counted")
		}
	})
}

// All clients together have a limit too.
func TestQueue(t *testing.T) {
	bubble(t, Limits{Downloads: 2, Queue: 3, DownloadTime: time.Minute}, func(respond <-chan struct{}) http.HandlerFunc {
		return func(http.ResponseWriter, *http.Request) { <-respond }
	}, func(t *testing.T, f *fixture, respond chan struct{}) {
		codes := make(chan int, 9)
		for i := range 9 {
			go func() {
				codes <- f.ask(t.Context(), fmt.Sprintf("/www.example.com/a/%d", i), sum("content"), fmt.Sprintf("10.0.0.%d", i)).Code
			}()
		}
		synctest.Wait()
		if len(codes) != 4 || f.calls.Load() != 2 {
			t.Errorf("%d were sent away and %d downloads run", len(codes), f.calls.Load())
		}
		// Who waits too long is sent away as well.
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if len(codes) != 9 {
			t.Errorf("%d answers after two minutes", len(codes))
		}
		close(respond)
	})
}

func TestLimitsCheck(t *testing.T) {
	if err := DefaultLimits.Check(); err != nil {
		t.Error(err)
	}
	for _, change := range []func(*Limits){
		func(l *Limits) { l.Downloads = -1 }, func(l *Limits) { l.ClientBytesPerDay = -1 },
		func(l *Limits) { l.ClientDownloads = l.Downloads }, func(l *Limits) { l.ClientDownloads = 0 },
	} {
		l := DefaultLimits
		change(&l)
		if l.Check() == nil {
			t.Errorf("%+v is accepted", l)
		}
	}
}

// A request that saw no file, and comes to download it only after another one
// did, takes that.
func TestLooksAgain(t *testing.T) {
	f := serve(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "content") })
	const file = "/www.example.com/a/x.jar"
	if w := f.ask(t.Context(), file, sum("content"), "10.0.0.1"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	s, address := f.table.Find(file)
	d, err := digest.Parse(sum("content"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.fetch(t.Context(), s, store.Key{Source: s.Name, Address: address, Digest: d}, "10.0.0.2")
	if err != nil || f.calls.Load() != 1 {
		t.Fatalf("%v after %d downloads", err, f.calls.Load())
	}
	r.Close()
}

// Only whole files and parts are answers, never one without a file that a
// client could take for one.
func TestPartsAndConditions(t *testing.T) {
	f := serve(t, "", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "content") })
	const file = "/www.example.com/a/x.jar"
	for _, tt := range []struct {
		header []string
		status int
		body   string
		reason string
	}{
		{[]string{"If-None-Match", `"` + sum("content") + `"`}, 200, "content", ""},
		{[]string{"If-Match", `"other"`}, 200, "content", ""},
		{[]string{"Range", "bytes=3-4"}, 206, "te", ""},
		{[]string{"Range", "bytes=70-"}, 416, "", "range"},
	} {
		w := f.ask(t.Context(), file, sum("content"), "10.0.0.1", tt.header...)
		if w.Code != tt.status || tt.body != "" && w.Body.String() != tt.body || w.Header().Get(ReasonHeader) != tt.reason {
			t.Errorf("%v: %d %q %q", tt.header, w.Code, w.Body, w.Header().Get(ReasonHeader))
		}
	}
}

// What is downloaded for one client in a day is bounded, wrong files included.
func TestBytesPerDay(t *testing.T) {
	bubble(t, Limits{ClientBytesPerDay: 20, BytesPerDay: 40}, func(<-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "ten bytes.")
		}
	}, func(t *testing.T, f *fixture, _ chan struct{}) {
		get := func(client string, i int, digest string) int {
			return f.ask(t.Context(), fmt.Sprintf("/www.example.com/a/%s-%d", client, i), digest, client).Code
		}
		// The second file fits exactly.
		if a, b, c := get("10.0.0.1", 1, sum("wrong")), get("10.0.0.1", 2, sum("ten bytes.")), get("10.0.0.1", 3, sum("ten bytes.")); a != 502 || b != 200 || c != 503 {
			t.Errorf("one client gets %d, %d, %d", a, b, c)
		}
		if a := get("10.0.0.2", 1, sum("ten bytes.")); a != 200 {
			t.Errorf("another client gets %d", a)
		}
		if a := get("10.0.0.2", 1, sum("ten bytes.")); a != 200 {
			t.Errorf("a cached file costs nothing, but gets %d", a)
		}
		time.Sleep(24 * time.Hour)
		if a := get("10.0.0.1", 3, sum("ten bytes.")); a != 200 {
			t.Errorf("the next day: %d", a)
		}
	})
}

// A full cache says so, and goes on for others.
func TestNoRoom(t *testing.T) {
	bubble(t, Limits{}, func(respond <-chan struct{}) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/s/slow" {
				w.Header().Set("Content-Length", "60")
				w.(http.Flusher).Flush()
				<-respond
			}
			_, _ = io.WriteString(w, strings.Repeat("x", 60))
		}
	}, func(t *testing.T, f *fixture, respond chan struct{}) {
		f.free.Store(100)
		content := sum(strings.Repeat("x", 60))
		done := make(chan int)
		go func() { done <- f.ask(t.Context(), "/www.example.com/s/slow", content, "10.0.0.1").Code }()
		synctest.Wait()
		if w := f.ask(t.Context(), "/www.example.com/s/fast", content, "10.0.0.2"); w.Code != 503 || w.Header().Get(ReasonHeader) != "no-room" {
			t.Errorf("without room: %d %s", w.Code, w.Header().Get(ReasonHeader))
		}
		close(respond)
		if code := <-done; code != 200 {
			t.Errorf("the first one gets %d", code)
		}
		if w := f.ask(t.Context(), "/www.example.com/s/fast", content, "10.0.0.2"); w.Code != 200 {
			t.Errorf("later: %d", w.Code)
		}
	})
}
