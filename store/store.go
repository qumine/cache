// Package store keeps files on a disk of its own, each checked against its
// checksum before anyone can read it. Losing the disk only means downloading
// again.
package store

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qumine/cache/digest"
)

var (
	// ErrAbsent is a file that isn't there, or no longer.
	ErrAbsent = errors.New("the file isn't in the cache")
	// ErrNoRoom is a file that doesn't fit, whatever goes for it.
	ErrNoRoom = errors.New("the cache has no room for the file")
	// ErrMismatch is a file whose bytes don't match its checksum.
	ErrMismatch = errors.New("the file doesn't match its checksum")
)

const (
	partSuffix = ".part"
	metaSuffix = ".json"
	// touchEvery is how exactly the last use of a file is known after a restart.
	touchEvery = 10 * time.Minute
)

// A Key is what a file is known by. The same bytes at another address are
// another file: a checksum alone doesn't say that a site has it.
type Key struct {
	Source  string
	Address string
	Digest  digest.Digest
}

func (k Key) id() string {
	sum := sha256.Sum256([]byte(k.Source + "\n" + k.Address + "\n" + k.Digest.String()))
	return hex.EncodeToString(sum[:])
}

// A Pool is a share of the disk.
type Pool struct {
	Size int64
	Idle time.Duration // 0 keeps files that nobody uses
}

// An Eviction is a file that went before anyone asked for it, or was too old.
type Eviction struct {
	Pool   string
	Reason string // "room", "idle", "damaged" or "replaced"
	Unused time.Duration
}

// Config describes a Store.
type Config struct {
	Dir   string
	Pools map[string]Pool
	// KeepFree is how much of the disk stays free, and Drafts how much more is
	// for downloads that run, which never take more. The pools should leave both.
	KeepFree, Drafts int64
	// PerFile is what a file takes besides its bytes, so that many small ones
	// can't take more of the disk than their pool.
	PerFile int64
	// Pool returns the pool of a file with this size found at the start, or
	// false for one that the rules no longer allow, which goes.
	Pool    func(k Key, size int64) (string, bool)
	OnEvict func(Eviction)
	// Free returns the free bytes of the disk. Nil asks the system.
	Free func() (int64, error)
}

// A Store is the files of one directory, which no other process may use: it
// notices a file that was changed by its size or time only, until the next start.
type Store struct {
	cfg Config

	// disk is held while files come and go, which can be slow. Whoever only
	// reads doesn't wait for it. It is taken before mu.
	disk sync.Mutex
	// reserved is what drafts may still write.
	reserved int64

	mu    sync.Mutex // never held during work on the disk
	files map[string]*file
	pools map[string]*pool
}

type pool struct {
	Pool
	used int64
}

type file struct {
	key     Key
	id      string
	pool    string
	size    int64
	used    time.Time
	touched time.Time
	readers int
	// unused is how long nobody used the file when it left the index.
	unused time.Duration
	// verified is the file as it was when its checksum was last found right.
	verified os.FileInfo
	check    sync.Mutex
}

// meta is what is kept beside each file. Its own time of change is the file's
// last use.
type meta struct {
	Source  string    `json:"source"`
	Address string    `json:"address"`
	Digest  string    `json:"digest"`
	Fetched time.Time `json:"fetched"`
}

// Open reads what the directory has. It deletes what a crash left unfinished and
// what the rules no longer allow.
func Open(cfg Config) (*Store, error) {
	if cfg.Free == nil {
		cfg.Free = func() (int64, error) { return freeBytes(cfg.Dir) }
	}
	if cfg.OnEvict == nil {
		cfg.OnEvict = func(Eviction) {}
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{cfg: cfg, files: map[string]*file{}, pools: map[string]*pool{}}
	for name, p := range cfg.Pools {
		s.pools[name] = &pool{Pool: p}
	}
	entries, err := os.ReadDir(cfg.Dir)
	if err != nil {
		return nil, err
	}
	keep := map[string]bool{}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), metaSuffix)
		if !ok || !isID(id) {
			continue
		}
		f, err := s.load(id)
		if err != nil {
			return nil, err
		}
		if f == nil {
			continue
		}
		s.files[id], keep[id], keep[e.Name()] = f, true, true
		s.pools[f.pool].used += s.cost(f.size)
	}
	for _, e := range entries {
		// Only names of ours: a volume can have a lost+found of its own.
		base := strings.TrimSuffix(strings.TrimSuffix(e.Name(), metaSuffix), partSuffix)
		if isID(base) && !keep[e.Name()] {
			if err := os.Remove(filepath.Join(cfg.Dir, e.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
	}
	// A pool can be smaller than it was.
	s.disk.Lock()
	defer s.disk.Unlock()
	for name := range s.pools {
		s.shrink(name, 0)
		s.clear(name)
	}
	return s, nil
}

// cost is what a file of that size counts in its pool.
func (s *Store) cost(size int64) int64 { return size + s.cfg.PerFile }

func isID(s string) bool {
	raw, err := hex.DecodeString(s)
	return err == nil && len(raw) == sha256.Size
}

// load returns the file with the ID, or nil if it is incomplete or not allowed.
func (s *Store) load(id string) (*file, error) {
	raw, err := os.ReadFile(s.path(id) + metaSuffix)
	if err != nil {
		return nil, err
	}
	var m meta
	if json.Unmarshal(raw, &m) != nil {
		return nil, nil
	}
	d, err := digest.Parse(m.Digest)
	if err != nil {
		return nil, nil
	}
	k := Key{m.Source, m.Address, d}
	st, err := os.Lstat(s.path(id))
	if err != nil || k.id() != id || !st.Mode().IsRegular() {
		return nil, nil
	}
	name, ok := s.cfg.Pool(k, st.Size())
	if !ok || s.pools[name] == nil {
		return nil, nil
	}
	used, err := os.Stat(s.path(id) + metaSuffix)
	if err != nil {
		return nil, err
	}
	return &file{key: k, id: id, pool: name, size: st.Size(), used: used.ModTime(), touched: used.ModTime()}, nil
}

func (s *Store) path(id string) string { return filepath.Join(s.cfg.Dir, id) }

// A Reader is an open file of the store. It stays readable until it is closed.
type Reader struct {
	*os.File
	close func()
}

// Close lets the file go when its room is needed.
func (r *Reader) Close() error {
	err := r.File.Close()
	r.close()
	return err
}

// Get opens the file with the key, or returns ErrAbsent. It reads the whole file
// first if it changed, or wasn't used since the start.
func (s *Store) Get(k Key) (*Reader, error) {
	s.mu.Lock()
	f := s.files[k.id()]
	if f == nil {
		s.mu.Unlock()
		return nil, ErrAbsent
	}
	f.readers++
	s.mu.Unlock()
	release := sync.OnceFunc(func() { s.mu.Lock(); f.readers--; s.mu.Unlock() })
	r, err := s.open(f)
	if err != nil {
		release()
		s.disk.Lock()
		s.drop(f, "damaged")
		s.disk.Unlock()
		return nil, errors.Join(ErrAbsent, err)
	}
	s.mu.Lock()
	now := time.Now()
	f.used = now
	touch := now.Sub(f.touched) >= touchEvery
	if touch {
		f.touched = now
	}
	s.mu.Unlock()
	if touch {
		_ = os.Chtimes(s.path(f.id)+metaSuffix, now, now)
	}
	return &Reader{File: r, close: release}, nil
}

func (s *Store) open(f *file) (*os.File, error) {
	f.check.Lock()
	defer f.check.Unlock()
	r, err := os.Open(s.path(f.id))
	if err != nil {
		return nil, err
	}
	st, err := r.Stat()
	if err == nil && f.verified != nil && os.SameFile(st, f.verified) && st.Size() == f.verified.Size() && st.ModTime().Equal(f.verified.ModTime()) {
		return r, nil
	}
	if err == nil && st.Size() != f.size {
		err = ErrMismatch
	}
	h := f.key.Digest.New()
	if err == nil {
		_, err = io.Copy(h, r)
	}
	if err == nil && !f.key.Digest.Matches(h) {
		err = ErrMismatch
	}
	if err == nil {
		_, err = r.Seek(0, io.SeekStart)
	}
	if err != nil {
		r.Close()
		return nil, err
	}
	f.verified = st
	return r, nil
}

// take removes those files of the pool from the index that pick returns. It
// chooses among the ones that nobody reads, the one unused for longest first.
// From then on nobody can open them, so that erase can delete them without mu.
func (s *Store) take(name string, pick func(idle []*file) []*file) []*file {
	s.mu.Lock()
	defer s.mu.Unlock()
	var idle []*file
	for _, f := range s.files {
		if f.pool == name && f.readers == 0 {
			idle = append(idle, f)
		}
	}
	slices.SortFunc(idle, func(a, b *file) int { return cmp.Or(a.used.Compare(b.used), cmp.Compare(a.id, b.id)) })
	taken := pick(idle)
	for _, f := range taken {
		s.forget(f)
	}
	return taken
}

// forget removes the file from the index. The caller holds mu.
func (s *Store) forget(f *file) {
	delete(s.files, f.id)
	s.pools[f.pool].used -= s.cost(f.size)
	f.unused = time.Since(f.used)
}

// erase deletes files that were removed from the index. The caller holds disk.
func (s *Store) erase(files []*file, reason string) {
	for _, f := range files {
		// The file goes first: without it, its description is deleted at the start.
		_ = os.Remove(s.path(f.id))
		_ = os.Remove(s.path(f.id) + metaSuffix)
		s.cfg.OnEvict(Eviction{Pool: f.pool, Reason: reason, Unused: f.unused})
	}
}

// drop deletes the file, also while somebody reads it, who can go on.
func (s *Store) drop(f *file, reason string) {
	s.mu.Lock()
	known := s.files[f.id] == f
	if known {
		s.forget(f)
	}
	s.mu.Unlock()
	if known {
		s.erase([]*file{f}, reason)
	}
}

// shrink deletes files of the pool, the one unused for longest first and none
// that is being read, until a file that counts size more fits. If that isn't
// possible, none goes. The caller holds disk.
func (s *Store) shrink(name string, size int64) bool {
	s.mu.Lock()
	fits := s.pools[name].used+size <= s.pools[name].Size
	s.mu.Unlock()
	if fits {
		return true
	}
	s.erase(s.take(name, func(idle []*file) []*file {
		p := s.pools[name]
		over := p.used + size - p.Size
		n := 0
		for ; over > 0 && n < len(idle); n++ {
			over -= s.cost(idle[n].size)
		}
		if fits = over <= 0; !fits {
			return nil
		}
		return idle[:n]
	}), "room")
	return fits
}

// reserve takes size bytes of the free disk for a draft. No file goes for it:
// whoever asks for a file that doesn't exist must not push out one that does.
func (s *Store) reserve(name string, size int64) error {
	p, ok := s.cfg.Pools[name]
	if !ok || s.cost(size) > p.Size {
		return ErrNoRoom
	}
	s.disk.Lock()
	defer s.disk.Unlock()
	if s.cfg.Drafts > 0 && s.reserved+size > s.cfg.Drafts {
		return ErrNoRoom
	}
	free, err := s.cfg.Free()
	if err != nil {
		return err
	}
	// What is reserved and not written yet still counts as free. What is written
	// counts twice until the draft ends, which only errs on the safe side.
	if free-s.reserved-size < s.cfg.KeepFree {
		return ErrNoRoom
	}
	s.reserved += size
	return nil
}

// clear deletes files of the pool until there is room for the next downloads,
// if the disk is fuller than the pools say. The caller holds disk.
func (s *Store) clear(name string) {
	for {
		free, err := s.cfg.Free()
		// What drafts wrote comes back or is counted at their Commit. Until then it
		// must not cost anyone a file.
		missing := s.cfg.KeepFree + s.cfg.Drafts - free - s.reserved
		if err != nil || missing <= 0 {
			return
		}
		oldest := s.take(name, func(idle []*file) []*file {
			n := 0
			for ; missing > 0 && n < len(idle); n++ {
				missing -= s.cost(idle[n].size)
			}
			return idle[:n]
		})
		if len(oldest) == 0 {
			return
		}
		s.erase(oldest, "room")
	}
}

// Sweep deletes files that nobody used for longer than their pool allows.
func (s *Store) Sweep() {
	s.disk.Lock()
	defer s.disk.Unlock()
	for name, p := range s.cfg.Pools {
		s.clear(name)
		if p.Idle == 0 {
			continue
		}
		s.erase(s.take(name, func(idle []*file) []*file {
			n := 0
			for n < len(idle) && time.Since(idle[n].used) > p.Idle {
				n++
			}
			return idle[:n]
		}), "idle")
	}
}

// Usage is what a pool holds, and may.
type Usage struct {
	Files       int
	Bytes, Size int64
}

// Usage returns each pool's.
func (s *Store) Usage() map[string]Usage {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]Usage{}
	for name, p := range s.pools {
		out[name] = Usage{Bytes: p.used, Size: p.Size}
	}
	for _, f := range s.files {
		u := out[f.pool]
		u.Files++
		out[f.pool] = u
	}
	return out
}

// A Draft is a file being written. Nobody can read it before Commit.
type Draft struct {
	s        *Store
	key      Key
	pool     string
	reserved int64
	f        *os.File
	h        hash.Hash
	size     int64
	done     bool
}

// Create starts a file of at most size bytes, if the disk has room for it. Only
// one draft of a key may exist at a time. End it with Commit or Abort.
func (s *Store) Create(k Key, pool string, size int64) (*Draft, error) {
	if err := s.reserve(pool, size); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.path(k.id())+partSuffix, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		s.unreserve(size)
		return nil, err
	}
	return &Draft{s: s, key: k, pool: pool, reserved: size, f: f, h: k.Digest.New()}, nil
}

func (s *Store) unreserve(size int64) {
	s.disk.Lock()
	s.reserved -= size
	s.disk.Unlock()
}

func (d *Draft) Write(p []byte) (int, error) {
	if d.size+int64(len(p)) > d.reserved {
		return 0, fmt.Errorf("%w: it is larger than announced", ErrMismatch)
	}
	n, err := d.f.Write(p)
	d.h.Write(p[:n])
	d.size += int64(n)
	return n, err
}

// Commit checks the file, makes room for it in its pool and lets others read it.
// Otherwise it is gone.
func (d *Draft) Commit() error {
	defer d.Abort()
	if !d.key.Digest.Matches(d.h) {
		return ErrMismatch
	}
	id := d.key.id()
	part := d.s.path(id) + partSuffix
	now := time.Now()
	raw, err := json.Marshal(meta{d.key.Source, d.key.Address, d.key.Digest.String(), now.UTC()})
	if err != nil {
		return err
	}
	if err := errors.Join(d.f.Sync(), d.f.Close()); err != nil {
		return err
	}
	st, err := os.Stat(part)
	if err != nil {
		return err
	}
	d.s.disk.Lock()
	defer d.s.disk.Unlock()
	d.s.mu.Lock()
	old := d.s.files[id]
	d.s.mu.Unlock()
	if old != nil {
		d.s.drop(old, "replaced")
	}
	if !d.s.shrink(d.pool, d.s.cost(d.size)) {
		return ErrNoRoom
	}
	if err := os.WriteFile(d.s.path(id)+metaSuffix, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(part, d.s.path(id)); err != nil {
		return err
	}
	d.s.mu.Lock()
	d.s.files[id] = &file{key: d.key, id: id, pool: d.pool, size: d.size, used: now, touched: now, verified: st}
	d.s.pools[d.pool].used += d.s.cost(d.size)
	d.s.mu.Unlock()
	d.s.reserved -= d.reserved
	d.done = true
	d.s.clear(d.pool)
	return nil
}

// Abort deletes a draft that wasn't committed, and gives its room back.
func (d *Draft) Abort() {
	if d.done {
		return
	}
	d.done = true
	_ = d.f.Close()
	_ = os.Remove(d.s.path(d.key.id()) + partSuffix)
	d.s.unreserve(d.reserved)
}
