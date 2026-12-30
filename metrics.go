package cache

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/qumine/cache/source"
	"github.com/qumine/cache/store"
	"github.com/qumine/cache/upstream"
)

// Metrics count what the cache does. Labels only ever hold names of the
// configuration and fixed words, never an address or a client.
type Metrics struct {
	requests, sent, fetched, fetches, mismatches, evictions, wanted *prometheus.CounterVec
	usage                                                           prometheus.Collector

	mu sync.Mutex
	// doubted are the clients that expected a checksum the site didn't match.
	doubted map[store.Key]*doubt
}

type doubt struct {
	clients map[string]bool
	until   time.Time
}

const (
	// confirmedBy is how many clients must expect the same before a mismatch is
	// taken for the site's fault, within doubtTime.
	confirmedBy = 3
	doubtTime   = 24 * time.Hour
	// wantedWithin is how short after its last use a file goes for lack of room
	// before the pool counts as too small.
	wantedWithin = 72 * time.Hour
)

// NewMetrics returns the metrics of a cache with the store, which may be nil.
func NewMetrics(s *store.Store) *Metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "qumine_cache_" + name, Help: help}, labels)
	}
	return &Metrics{
		requests:   counter("requests_total", "Requests by source and result: hit, miss, or why there was no file. An empty source is an address of none.", "source", "result"),
		sent:       counter("sent_bytes_total", "Bytes of files sent to clients.", "source"),
		fetched:    counter("fetched_bytes_total", "Bytes downloaded from sites, of files that weren't kept too.", "source"),
		fetches:    counter("fetches_total", "Tries to download a file, by result: ok, mismatch, not_found, refused, too_large, no_room, busy or unavailable.", "source", "result"),
		mismatches: counter("mismatches_total", "Files that didn't match the expected checksum. Confirmed ones are the site's fault, others may be a wrong request.", "source", "confirmed"),
		evictions:  counter("evictions_total", "Files deleted, by reason: room, idle, damaged or replaced.", "pool", "reason"),
		wanted:     counter("evictions_recently_used_total", "Files deleted for lack of room within three days of their last use. If it rises, the pool is too small.", "pool"),
		usage:      &usage{s},
		doubted:    map[store.Key]*doubt{},
	}
}

// Prepare makes every series of the table exist, so that a rate has a start.
func (m *Metrics) Prepare(t *source.Table) {
	for _, s := range t.Sources {
		if s.Off {
			continue
		}
		for _, r := range []string{"hit", "miss"} {
			m.requests.WithLabelValues(s.Name, r)
		}
		for _, r := range []string{"ok", "mismatch", "unavailable"} {
			m.fetches.WithLabelValues(s.Name, r)
		}
		for _, c := range []string{"true", "false"} {
			m.mismatches.WithLabelValues(s.Name, c)
		}
		m.sent.WithLabelValues(s.Name)
		m.fetched.WithLabelValues(s.Name)
	}
	for name := range t.Pools {
		m.wanted.WithLabelValues(name)
	}
}

// Collectors returns everything to register.
func (m *Metrics) Collectors() []prometheus.Collector {
	return []prometheus.Collector{m.requests, m.sent, m.fetched, m.fetches, m.mismatches, m.evictions, m.wanted, m.usage}
}

// Evicted is for store.Config.OnEvict.
func (m *Metrics) Evicted(e store.Eviction) {
	m.evictions.WithLabelValues(e.Pool, e.Reason).Inc()
	if e.Reason == "room" && e.Unused < wantedWithin {
		m.wanted.WithLabelValues(e.Pool).Inc()
	}
}

func (m *Metrics) served(source, result string, bytes int64) {
	m.requests.WithLabelValues(source, result).Inc()
	if bytes > 0 {
		m.sent.WithLabelValues(source).Add(float64(bytes))
	}
}

func (m *Metrics) downloaded(source string, bytes int64, err error) {
	result := "unavailable"
	if err == nil {
		result = "ok"
	}
	for _, e := range []struct {
		err  error
		name string
	}{
		{store.ErrMismatch, "mismatch"}, {store.ErrNoRoom, "no_room"}, {upstream.ErrNotFound, "not_found"},
		{upstream.ErrRefused, "refused"}, {upstream.ErrTooLarge, "too_large"}, {errBusy, "busy"},
	} {
		if errors.Is(err, e.err) {
			result = e.name
			break
		}
	}
	m.fetches.WithLabelValues(source, result).Inc()
	m.fetched.WithLabelValues(source).Add(float64(bytes))
}

// mismatched counts a file that didn't match the expected checksum. sure is
// whether that is certainly the site's fault.
func (m *Metrics) mismatched(source string, sure bool) {
	m.mismatches.WithLabelValues(source, strconv.FormatBool(sure)).Inc()
}

// expected notes that client expected a checksum that the site's file doesn't
// match. It reports whether that makes it the site's fault: once, when enough
// clients did.
func (m *Metrics) expected(key store.Key, client string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for k, d := range m.doubted {
		if now.After(d.until) {
			delete(m.doubted, k)
		}
	}
	d := m.doubted[key]
	if d == nil {
		if len(m.doubted) >= maxRemembered {
			return false
		}
		d = &doubt{clients: map[string]bool{}, until: now.Add(doubtTime)}
		m.doubted[key] = d
	}
	if len(d.clients) == confirmedBy || d.clients[client] {
		return false
	}
	d.clients[client] = true
	if len(d.clients) < confirmedBy {
		return false
	}
	m.mismatches.WithLabelValues(key.Source, "true").Inc()
	return true
}

// usage reads the store when somebody asks.
type usage struct{ s *store.Store }

var (
	usedDesc  = prometheus.NewDesc("qumine_cache_pool_used_bytes", "Bytes of files in a pool.", []string{"pool"}, nil)
	sizeDesc  = prometheus.NewDesc("qumine_cache_pool_size_bytes", "The most a pool may hold.", []string{"pool"}, nil)
	filesDesc = prometheus.NewDesc("qumine_cache_pool_files", "Files in a pool.", []string{"pool"}, nil)
)

func (u *usage) Describe(ch chan<- *prometheus.Desc) { ch <- usedDesc; ch <- sizeDesc; ch <- filesDesc }

func (u *usage) Collect(ch chan<- prometheus.Metric) {
	if u.s == nil {
		return
	}
	for name, p := range u.s.Usage() {
		ch <- prometheus.MustNewConstMetric(usedDesc, prometheus.GaugeValue, float64(p.Bytes), name)
		ch <- prometheus.MustNewConstMetric(sizeDesc, prometheus.GaugeValue, float64(p.Size), name)
		ch <- prometheus.MustNewConstMetric(filesDesc, prometheus.GaugeValue, float64(p.Files), name)
	}
}
