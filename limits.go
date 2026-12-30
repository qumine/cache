package cache

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

// Limits keep one client, or all of them, from taking the cache away from
// others. A client is an IP address. 0 is without a limit.
type Limits struct {
	// Downloads is how many run at once, and Queue how many more may wait.
	Downloads, Queue int
	// Requests is how many are answered at once, those that wait included.
	Requests int
	// ClientDownloads and ClientRequests are the same for each client.
	ClientDownloads, ClientRequests int
	// BytesPerDay is how much is downloaded in a day (UTC), files that turned
	// out wrong included, and ClientBytesPerDay how much of it for one client. A
	// restart begins a new count.
	BytesPerDay, ClientBytesPerDay int64
	// DownloadTime is how long one may take, its wait included.
	DownloadTime time.Duration
}

// DefaultLimits suit a few hundred servers.
var DefaultLimits = Limits{
	Downloads: 16, Queue: 128, Requests: 512, ClientDownloads: 4, ClientRequests: 32,
	BytesPerDay: 500 << 30, ClientBytesPerDay: 50 << 30, DownloadTime: 15 * time.Minute,
}

var errBusy = errors.New("too much runs already")

// Check reports limits that mean nothing, or leave everything to one client.
func (l Limits) Check() error {
	for _, n := range []int64{int64(l.Downloads), int64(l.Queue), int64(l.Requests), int64(l.ClientDownloads), int64(l.ClientRequests), l.BytesPerDay, l.ClientBytesPerDay, int64(l.DownloadTime)} {
		if n < 0 {
			return errors.New("a limit can't be negative")
		}
	}
	if l.Downloads > 1 && (l.ClientDownloads == 0 || l.ClientDownloads >= l.Downloads) {
		return errors.New("one client may take all downloads: allow it fewer than run at once")
	}
	return nil
}

const (
	// How long the cache remembers that a site's file was wrong, or missing.
	rememberWrong   = 10 * time.Minute
	rememberMissing = time.Minute
	maxRemembered   = 4096
	maxClients      = 65536
)

// gate counts the requests being answered.
type gate struct {
	limits  Limits
	mu      sync.Mutex
	all     int
	clients map[string]int
}

func newGate(l Limits) *gate { return &gate{limits: l, clients: map[string]int{}} }

func (g *gate) enter(client string) (leave func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if full(g.all, g.limits.Requests) || full(g.clients[client], g.limits.ClientRequests) {
		return nil, false
	}
	g.all++
	g.clients[client]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.all--
		if g.clients[client]--; g.clients[client] == 0 {
			delete(g.clients, client)
		}
	}, true
}

func full(n, limit int) bool { return limit > 0 && n >= limit }

// fills are the downloads that run or wait, and the ones that failed for good
// a moment ago.
type fills struct {
	limits Limits
	slots  chan struct{}

	mu      sync.Mutex
	running map[store.Key]*fill
	clients map[string]int
	wrong   map[store.Key]remembered
	day     int64
	spent   int64
	spentBy map[string]int64
}

// A fill is a download that everyone who asks for the file waits for. It goes
// on when they leave.
type fill struct {
	done chan struct{}
	err  error
}

type remembered struct {
	err   error
	until time.Time
}

func newFills(l Limits) *fills {
	f := &fills{limits: l, running: map[store.Key]*fill{}, clients: map[string]int{}, wrong: map[store.Key]remembered{}, spentBy: map[string]int64{}}
	if l.Downloads > 0 {
		f.slots = make(chan struct{}, l.Downloads)
	}
	return f
}

// join returns the download of the key, which it starts with run if there is
// none. run calls spend for the bytes it read, and stops at its error.
func (f *fills) join(key store.Key, client string, run func(ctx context.Context, spend func(int64) error) error) (*fill, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.running[key]; r != nil {
		return r, nil
	}
	if w, ok := f.wrong[key]; ok {
		if time.Now().Before(w.until) {
			return nil, w.err
		}
		delete(f.wrong, key)
	}
	if f.limits.Downloads > 0 && len(f.running) >= f.limits.Downloads+f.limits.Queue || full(f.clients[client], f.limits.ClientDownloads) || f.overspent(client, 1) {
		return nil, errBusy
	}
	r := &fill{done: make(chan struct{})}
	f.running[key] = r
	f.clients[client]++
	go func() {
		err := f.run(client, run)
		f.mu.Lock()
		defer f.mu.Unlock()
		r.err = err
		f.remember(key, err)
		delete(f.running, key)
		if f.clients[client]--; f.clients[client] == 0 {
			delete(f.clients, client)
		}
		close(r.done)
	}()
	return r, nil
}

func (f *fills) run(client string, run func(ctx context.Context, spend func(int64) error) error) error {
	ctx := context.Background()
	if f.limits.DownloadTime > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, f.limits.DownloadTime)
		defer cancel()
	}
	if f.slots != nil {
		select {
		case f.slots <- struct{}{}:
			defer func() { <-f.slots }()
		case <-ctx.Done():
			return errBusy
		}
	}
	return run(ctx, func(n int64) error {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.newDay()
		f.spent += n
		if _, ok := f.spentBy[client]; ok || len(f.spentBy) < maxClients {
			f.spentBy[client] += n
		}
		if f.overspent(client, 0) {
			return errBusy
		}
		return nil
	})
}

func (f *fills) newDay() {
	if day := time.Now().Unix() / 86400; day != f.day {
		f.day, f.spent = day, 0
		clear(f.spentBy)
	}
}

// overspent reports whether n bytes more are too many.
func (f *fills) overspent(client string, n int64) bool {
	f.newDay()
	return f.limits.BytesPerDay > 0 && f.spent+n > f.limits.BytesPerDay ||
		f.limits.ClientBytesPerDay > 0 && f.spentBy[client]+n > f.limits.ClientBytesPerDay
}

// remember keeps a failure that asking again wouldn't change, for exactly this
// address and checksum.
func (f *fills) remember(key store.Key, err error) {
	var long time.Duration
	switch {
	case errors.Is(err, store.ErrMismatch):
		long = rememberWrong
	case errors.Is(err, upstream.ErrNotFound), errors.Is(err, upstream.ErrTooLarge), errors.Is(err, upstream.ErrRefused):
		long = rememberMissing
	default:
		return
	}
	now := time.Now()
	if len(f.wrong) >= maxRemembered {
		for k, w := range f.wrong {
			if now.After(w.until) {
				delete(f.wrong, k)
			}
		}
	}
	if len(f.wrong) < maxRemembered {
		f.wrong[key] = remembered{err, now.Add(long)}
	}
}
