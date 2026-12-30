package store

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"crypto/sha256"
	"encoding/hex"

	"github.com/qumine/cache/digest"
)

func key(content string) Key {
	sum := sha256.Sum256([]byte(content))
	return Key{"site", "https://files.example/" + content[:1], digest.Digest{Algorithm: digest.SHA256, Hex: hex.EncodeToString(sum[:])}}
}

func open(t *testing.T, dir string, size int64, change func(*Config)) *Store {
	t.Helper()
	cfg := Config{Dir: dir, Pools: map[string]Pool{"a": {Size: size}, "b": {Size: size, Idle: time.Hour}},
		Pool: func(Key, int64) (string, bool) { return "a", true }, Free: func() (int64, error) { return 1 << 30, nil }}
	if change != nil {
		change(&cfg)
	}
	s, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func put(s *Store, pool, content string) error {
	d, err := s.Create(key(content), pool, int64(len(content)))
	if err != nil {
		return err
	}
	defer d.Abort()
	if _, err := io.WriteString(d, content); err != nil {
		return err
	}
	return d.Commit()
}

func get(t *testing.T, s *Store, content string) bool {
	t.Helper()
	r, err := s.Get(key(content))
	if errors.Is(err, ErrAbsent) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := io.ReadAll(r); err != nil || string(got) != content {
		t.Fatalf("read %q, %v; want %q", got, err, content)
	}
	return true
}

func files(t *testing.T, dir string) int {
	t.Helper()
	e, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

// A file outlives a restart only as it was. What a crash left, a damaged file
// and one the rules no longer allow go.
func TestRestart(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, 100, nil)
	for _, c := range []string{"kept", "damaged", "shorter", "forbidden", "undescribed", "too large now"} {
		if err := put(s, "a", c); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(key("damaged").id(), "DAMAGED")
	write(key("shorter").id(), "s")
	write(key("undescribed").id()+metaSuffix, "{")
	write(key("unfinished").id()+partSuffix, "unf")
	write("lost+found", "not ours")
	s = open(t, dir, 100, func(c *Config) {
		c.Pool = func(k Key, size int64) (string, bool) { return "a", k != key("forbidden") && size <= 9 }
	})
	for content, want := range map[string]bool{"kept": true, "damaged": false, "shorter": false, "forbidden": false, "undescribed": false, "too large now": false} {
		if got := get(t, s, content); got != want {
			t.Errorf("%s is there: %v, want %v", content, got, want)
		}
	}
	if n := files(t, dir); n != 3 { // the file, its description and lost+found
		t.Errorf("%d files are left", n)
	}
	if u := s.Usage()["a"]; u.Files != 1 || u.Bytes != 4 {
		t.Errorf("the pool counts %+v", u)
	}
	// A file that changes while the store runs is checked again.
	write(key("kept").id(), "KEPT")
	if get(t, s, "kept") {
		t.Error("changed bytes were handed out")
	}
}

func TestWrongBytesAreNotKept(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, 5, nil)
	d, err := s.Create(key("right"), "a", 5)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(d, "wrong")
	if err := d.Commit(); !errors.Is(err, ErrMismatch) {
		t.Errorf("wrong bytes: %v", err)
	}
	if get(t, s, "right") || files(t, dir) != 0 {
		t.Error("wrong bytes are kept")
	}
	// Nor do they push out a file that is right.
	if err := put(s, "a", "good!"); err != nil {
		t.Fatal(err)
	}
	if d, err = s.Create(key("right"), "a", 5); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(d, "wrong")
	if err := d.Commit(); !errors.Is(err, ErrMismatch) || !get(t, s, "good!") {
		t.Errorf("wrong bytes pushed out a good file: %v", err)
	}
	d, err = s.Create(key("right"), "a", 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(d, "longer than said"); err == nil {
		t.Error("a file may be larger than its room")
	}
	d.Abort()
	if used := s.pools["a"].used; used != 5 || s.reserved != 0 {
		t.Errorf("it still counts %d used, %d reserved", used, s.reserved)
	}
}

// A full pool gives up the file unused for longest, never one that is read, and
// never another pool's.
func TestRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var gone []Eviction
		s := open(t, t.TempDir(), 10, func(c *Config) { c.OnEvict = func(e Eviction) { gone = append(gone, e) } })
		for _, c := range []string{"1111", "2222"} {
			if err := put(s, "a", c); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
		}
		if err := put(s, "b", "other pool"); err != nil {
			t.Fatal(err)
		}
		if !get(t, s, "1111") {
			t.Fatal("lost a file")
		}
		time.Sleep(time.Minute)
		if err := put(s, "a", "3333"); err != nil {
			t.Fatal(err)
		}
		if get(t, s, "2222") || !get(t, s, "1111") || !get(t, s, "3333") || !get(t, s, "other pool") {
			t.Error("the wrong file went")
		}
		if len(gone) != 1 || gone[0].Reason != "room" || gone[0].Unused != 2*time.Minute {
			t.Errorf("evictions: %+v", gone)
		}
		reading, err := s.Get(key("1111"))
		if err != nil {
			t.Fatal(err)
		}
		if err := put(s, "a", "44444444"); !errors.Is(err, ErrNoRoom) {
			t.Errorf("a file that is read made room: %v", err)
		}
		if !get(t, s, "3333") {
			t.Error("a file went although that wasn't enough")
		}
		reading.Close()
		if err := put(s, "a", "44444444"); err != nil {
			t.Error(err)
		}
		if err := put(s, "a", "too large for it"); !errors.Is(err, ErrNoRoom) {
			t.Errorf("a file larger than the pool: %v", err)
		}
		if !get(t, s, "44444444") {
			t.Error("a file that can't fit pushed others out")
		}
		time.Sleep(2 * time.Hour)
		s.Sweep()
		if get(t, s, "other pool") || !get(t, s, "44444444") {
			t.Error("only pool b has a limit for unused files")
		}
	})
}

// The real disk can be fuller than the pools say. Then files go, but never for
// one that isn't checked yet.
func TestDiskIsFull(t *testing.T) {
	free := int64(100)
	s := open(t, t.TempDir(), 1000, func(c *Config) {
		c.KeepFree, c.Drafts, c.Free = 50, 45, func() (int64, error) { return free, nil }
	})
	first, err := s.Create(key("first"), "a", 40)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(key("second"), "a", 20); !errors.Is(err, ErrNoRoom) {
		t.Errorf("the disk was promised twice: %v", err)
	}
	first.Abort()
	if err := put(s, "a", "kept"); err != nil {
		t.Fatal(err)
	}
	free = 51
	if err := put(s, "a", "xx"); !errors.Is(err, ErrNoRoom) {
		t.Errorf("a full disk took a file: %v", err)
	}
	if !get(t, s, "kept") {
		t.Error("a file went for one that was never there")
	}
	s.Sweep()
	if get(t, s, "kept") {
		t.Error("nothing makes room on a full disk")
	}
}

// The last use counts after a restart too, so that files in use stay.
func TestUseIsRemembered(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, 100, nil)
	if err := put(s, "a", "file"); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, key("file").id()+metaSuffix), old, old); err != nil {
		t.Fatal(err)
	}
	s = open(t, dir, 100, nil)
	if f := s.files[key("file").id()]; time.Since(f.used) < 23*time.Hour {
		t.Fatalf("used %s", f.used)
	}
	get(t, s, "file")
	s = open(t, dir, 100, nil)
	if f := s.files[key("file").id()]; time.Since(f.used) > time.Hour {
		t.Errorf("the last use is forgotten: %s", f.used)
	}
}

// Slow work on the disk doesn't hold up whoever reads other files.
func TestReadsDuringSlowDisk(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		slow := false
		s := open(t, dir, 100, func(c *Config) {
			c.Free = func() (int64, error) {
				if slow {
					time.Sleep(time.Hour)
				}
				return 1 << 30, nil
			}
		})
		if err := put(s, "a", "file"); err != nil {
			t.Fatal(err)
		}
		slow = true
		done := make(chan error)
		go func() { done <- put(s, "b", "other") }()
		synctest.Wait()
		start := time.Now()
		if !get(t, s, "file") || time.Since(start) != 0 {
			t.Errorf("reading took %s", time.Since(start))
		}
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// Many tiny files count for what they take on the disk.
func TestSmallFilesCount(t *testing.T) {
	s := open(t, t.TempDir(), 100, func(c *Config) { c.PerFile = 40 })
	for _, c := range []string{"1", "2", "3"} {
		if err := put(s, "a", c); err != nil {
			t.Fatal(err)
		}
	}
	if u := s.Usage()["a"]; u.Files != 2 || u.Bytes != 82 {
		t.Errorf("the pool has %+v", u)
	}
}

// A download that runs, or fails, costs no other file its place, whichever pool
// it is in and whenever the disk is swept.
func TestDraftsCostNoFile(t *testing.T) {
	free := int64(100)
	s := open(t, t.TempDir(), 1000, func(c *Config) {
		c.KeepFree, c.Drafts, c.Free = 50, 40, func() (int64, error) { return free, nil }
	})
	if err := put(s, "a", "kept"); err != nil {
		t.Fatal(err)
	}
	d, err := s.Create(key("draft"), "b", 40)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(d, strings.Repeat("x", 40)); err != nil {
		t.Fatal(err)
	}
	free -= 40
	if _, err := s.Create(key("more"), "b", 1); !errors.Is(err, ErrNoRoom) {
		t.Errorf("downloads take more than their room: %v", err)
	}
	s.Sweep()
	if !get(t, s, "kept") {
		t.Error("a sweep during a download took a file")
	}
	if err := d.Commit(); !errors.Is(err, ErrMismatch) {
		t.Fatal(err)
	}
	free += 40
	s.Sweep()
	if !get(t, s, "kept") || s.reserved != 0 {
		t.Errorf("a failed download took a file, or still has %d bytes", s.reserved)
	}
}

// A file that somebody opens while others go stays.
func TestReaderDuringEviction(t *testing.T) {
	var s *Store
	var reading *Reader
	s = open(t, t.TempDir(), 12, func(c *Config) {
		c.OnEvict = func(Eviction) {
			if reading == nil {
				reading, _ = s.Get(key("2222"))
			}
		}
	})
	for _, c := range []string{"1111", "2222", "3333"} {
		if err := put(s, "a", c); err != nil {
			t.Fatal(err)
		}
	}
	if err := put(s, "a", "4444"); err != nil || reading == nil {
		t.Fatal(err, reading)
	}
	if err := put(s, "a", "55555555"); !get(t, s, "2222") {
		t.Errorf("a file went while it was read (%v)", err)
	}
	reading.Close()
}

// Many use the store at once. The race detector watches.
func TestConcurrentUse(t *testing.T) {
	s := open(t, t.TempDir(), 40, func(c *Config) { c.Pools = map[string]Pool{"a": {Size: 40, Idle: time.Nanosecond}, "b": {Size: 40}} })
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 40 {
				content := strings.Repeat(string(rune('a'+(i+j)%12)), 9)
				_ = put(s, []string{"a", "b"}[i%2], fmt.Sprintf("%d%s", i, content))
				if r, err := s.Get(key(fmt.Sprintf("%d%s", i, content))); err == nil {
					if got, err := io.ReadAll(r); err != nil || string(got) != fmt.Sprintf("%d%s", i, content) {
						t.Errorf("read %q, %v", got, err)
					}
					r.Close()
				}
				if j%8 == 0 {
					s.Sweep()
				}
				s.Usage()
			}
		})
	}
	wg.Wait()
	var bytes int64
	for _, u := range s.Usage() {
		bytes += u.Bytes
	}
	var want int64
	for _, f := range s.files {
		want += f.size
	}
	if s.reserved != 0 || bytes != want {
		t.Errorf("%d bytes are reserved, %d counted for %d", s.reserved, bytes, want)
	}
}

// Somebody reads a file that turns out damaged for the next one. The race
// detector watches.
func TestDamagedWhileRead(t *testing.T) {
	dir := t.TempDir()
	for i := range 20 {
		s := open(t, dir, 1000, func(c *Config) { c.OnEvict = func(Eviction) {} })
		content := fmt.Sprintf("%d content", i)
		if err := put(s, "a", content); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				if r, err := s.Get(key(content)); err == nil {
					r.Close()
				}
			})
		}
		wg.Go(func() { _ = os.Remove(filepath.Join(dir, key(content).id())) })
		wg.Wait()
		if get(t, s, content) {
			t.Fatal("a file that is gone is still there")
		}
	}
}
