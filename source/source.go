// Package source holds the rules of where the cache may fetch files, and which.
// A request can only ever pick from them.
package source

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/qumine/cache/digest"
)

//go:embed defaults.yaml
var defaults []byte

// A Source is a site and what of it the cache may keep.
type Source struct {
	Name string `yaml:"name"`
	// Off keeps the source in the table without fetching or serving any of
	// its files.
	Off bool `yaml:"off"`
	// URLs are what its files' addresses start with: https and a path that
	// ends with a slash.
	URLs []string `yaml:"urls"`
	// Files are patterns of path.Match for the last part of an address. None
	// allows every name.
	Files []string `yaml:"files"`
	// Redirects are the other hosts it may send the cache to.
	Redirects []string `yaml:"redirects"`
	// Digests are the algorithms a request may name a file's checksum in.
	Digests []string `yaml:"digests"`
	// SHA1InPath requires a SHA-1 to be part of the address too, as a site
	// does that names its files by it.
	SHA1InPath bool   `yaml:"sha1InPath"`
	UserAgent  string `yaml:"userAgent"`
	// Pool is the share of the disk its files are in.
	Pool    string `yaml:"pool"`
	MaxFile Size   `yaml:"maxFile"`

	prefixes []prefix
}

type prefix struct{ host, path string }

// A Pool is a share of the disk. When it is full, its file that nobody used for
// longest goes.
type Pool struct {
	Size Size `yaml:"size"`
	// Idle is how long a file stays that nobody uses. 0 is without a limit.
	Idle Duration `yaml:"idle"`
}

// file is what the defaults and a configuration file hold.
type file struct {
	Pools   map[string]Pool `yaml:"pools"`
	Sources []Source        `yaml:"sources"`
	Enable  []string        `yaml:"enable"`
	Disable []string        `yaml:"disable"`
	Blocked []string        `yaml:"blocked"`
}

// A Table is the rules in force.
type Table struct {
	Pools   map[string]Pool
	Sources []*Source
	blocked map[digest.Digest]bool
}

// Load returns the defaults with the changes of a configuration file, which may
// be empty.
func Load(config []byte) (*Table, error) {
	base, err := read(defaults)
	if err != nil {
		return nil, fmt.Errorf("the built-in sources: %w", err)
	}
	own, err := read(config)
	if err != nil {
		return nil, err
	}
	t := &Table{Pools: base.Pools, blocked: map[digest.Digest]bool{}}
	maps.Copy(t.Pools, own.Pools)
	for i := range base.Sources {
		t.Sources = append(t.Sources, &base.Sources[i])
	}
	seen := map[string]bool{}
	for i := range own.Sources {
		s := &own.Sources[i]
		if seen[s.Name] {
			return nil, fmt.Errorf("source %q appears twice", s.Name)
		}
		seen[s.Name] = true
		if at := slices.IndexFunc(t.Sources, func(o *Source) bool { return o.Name == s.Name }); at >= 0 {
			t.Sources[at] = s
		} else {
			t.Sources = append(t.Sources, s)
		}
	}
	for _, change := range []struct {
		names []string
		off   bool
	}{{own.Enable, false}, {own.Disable, true}} {
		for _, name := range change.names {
			s := t.Source(name)
			if s == nil {
				return nil, fmt.Errorf("there is no source %q to switch on or off", name)
			}
			s.Off = change.off
		}
	}
	for _, b := range own.Blocked {
		d, err := digest.Parse(b)
		if err != nil {
			return nil, fmt.Errorf("blocked file %q: %w", b, err)
		}
		t.blocked[d] = true
	}
	for name, p := range t.Pools {
		if p.Size <= 0 || p.Idle < 0 {
			return nil, fmt.Errorf("pool %q needs a size", name)
		}
	}
	for _, s := range t.Sources {
		if err := s.check(t.Pools); err != nil {
			return nil, fmt.Errorf("source %q: %w", s.Name, err)
		}
	}
	return t, nil
}

func read(data []byte) (file, error) {
	var f file
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
		return f, err
	}
	if err := d.Decode(new(file)); !errors.Is(err, io.EOF) {
		return f, errors.New("the configuration is more than one document")
	}
	return f, nil
}

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

func (s *Source) check(pools map[string]Pool) error {
	if !namePattern.MatchString(s.Name) {
		return errors.New("a name has lowercase letters, digits and hyphens")
	}
	if len(s.URLs) == 0 || len(s.Digests) == 0 {
		return errors.New("urls and digests are required")
	}
	for _, raw := range s.URLs {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || !hostPattern.MatchString(u.Host) || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
			!strings.HasSuffix(u.Path, "/") || !clean(strings.TrimSuffix(u.EscapedPath(), "/")) && u.Path != "/" {
			return fmt.Errorf("%q isn't an https address with a lowercase host and a path that ends with a slash", raw)
		}
		s.prefixes = append(s.prefixes, prefix{u.Host, u.EscapedPath()})
	}
	for _, h := range s.Redirects {
		if !hostPattern.MatchString(h) {
			return fmt.Errorf("redirect host %q isn't a lowercase host name", h)
		}
	}
	for _, f := range s.Files {
		if _, err := path.Match(f, "x"); err != nil {
			return fmt.Errorf("file pattern %q: %w", f, err)
		}
	}
	for _, d := range s.Digests {
		if !digest.Known(d) {
			return fmt.Errorf("unknown digest %q", d)
		}
	}
	p, ok := pools[s.Pool]
	if !ok {
		return fmt.Errorf("unknown pool %q", s.Pool)
	}
	if s.MaxFile <= 0 || s.MaxFile > p.Size {
		return errors.New("maxFile is required, and at most the size of its pool")
	}
	return nil
}

// Source returns the source of that name, also one that is off, or nil.
func (t *Table) Source(name string) *Source {
	for _, s := range t.Sources {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// Blocked reports whether the file with the digest is never to be handed out.
func (t *Table) Blocked(d digest.Digest) bool { return t.blocked[d] }

// Find returns the source that has the file a request asks for, by its target
// "/<host>/<path>", and the file's address. It returns nil for anything that
// isn't exactly such an address in a source that is on.
func (t *Table) Find(target string) (*Source, string) {
	target, rooted := strings.CutPrefix(target, "/")
	host, rest, ok := strings.Cut(target, "/")
	if !rooted || !ok || !hostPattern.MatchString(host) || !clean("/"+rest) {
		return nil, ""
	}
	rest = "/" + rest
	name, err := url.PathUnescape(path.Base(rest))
	if err != nil {
		return nil, ""
	}
	for _, s := range t.Sources {
		if !s.Off && s.has(host, rest, name) {
			return s, "https://" + host + rest
		}
	}
	return nil, ""
}

// Has reports whether address, as Find returned it once, is still in the source.
func (s *Source) Has(address string) bool {
	host, rest, ok := strings.Cut(strings.TrimPrefix(address, "https://"), "/")
	name, err := url.PathUnescape(path.Base(rest))
	return ok && err == nil && s.has(host, "/"+rest, name)
}

func (s *Source) has(host, rest, name string) bool {
	return slices.ContainsFunc(s.prefixes, func(p prefix) bool {
		return p.host == host && strings.HasPrefix(rest, p.path) && len(rest) > len(p.path)
	}) && (len(s.Files) == 0 || slices.ContainsFunc(s.Files, func(f string) bool {
		ok, _ := path.Match(f, name)
		return ok
	}))
}

// Accepts returns why the source can't vouch for the file at address by d, or
// nil.
func (s *Source) Accepts(address string, d digest.Digest) error {
	if !slices.Contains(s.Digests, d.Algorithm) {
		return fmt.Errorf("%s names its files by %s", s.Name, strings.Join(s.Digests, " or "))
	}
	if d.Algorithm == digest.SHA1 && s.SHA1InPath && !slices.Contains(strings.Split(address, "/"), d.Hex) {
		return fmt.Errorf("%s has the SHA-1 in the address, and this one is another", s.Name)
	}
	return nil
}

// Vouches reports whether the address itself names the checksum, so that other
// bytes can only be the site's fault, never the request's.
func (s *Source) Vouches(address string, d digest.Digest) bool {
	return slices.Contains(strings.Split(address, "/"), d.Hex)
}

// MayRedirect reports whether the source may send the cache to host.
func (s *Source) MayRedirect(host string) bool {
	return slices.Contains(s.Redirects, host) || slices.ContainsFunc(s.prefixes, func(p prefix) bool { return p.host == host })
}

// clean reports whether an escaped path has one reading only: no empty, "." or
// ".." part, and none that hides one or a slash in escapes.
func clean(p string) bool {
	if len(p) < 2 || len(p) > 2048 || p[0] != '/' {
		return false
	}
	for part := range strings.SplitSeq(p[1:], "/") {
		name, err := url.PathUnescape(part)
		if err != nil || name == "" || name == "." || name == ".." || strings.ContainsFunc(name, func(r rune) bool {
			return r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '�'
		}) || strings.ContainsAny(part, "?#") {
			return false
		}
	}
	return true
}

// A Size is a number of bytes, written as 512, 64Mi or 14Gi.
type Size int64

// UnmarshalYAML reads what ParseSize does.
func (s *Size) UnmarshalYAML(n *yaml.Node) error {
	v, err := ParseSize(n.Value)
	*s = v
	return err
}

// ParseSize reads a Size.
func ParseSize(text string) (Size, error) {
	number, unit := text, int64(1)
	for suffix, u := range map[string]int64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30, "Ti": 1 << 40} {
		if n, ok := strings.CutSuffix(text, suffix); ok {
			number, unit = n, u
		}
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n < 0 || n > (1<<62)/unit {
		return 0, fmt.Errorf("%q isn't a size such as 512Mi or 14Gi", text)
	}
	return Size(n * unit), nil
}

// A Duration is a time.Duration that can also be written in days, as 90d.
type Duration time.Duration

// UnmarshalYAML reads days, or what time.ParseDuration does.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	if days, ok := strings.CutSuffix(n.Value, "d"); ok {
		v, err := strconv.ParseUint(days, 10, 16)
		if err != nil {
			return fmt.Errorf("%q isn't a duration such as 90d or 12h", n.Value)
		}
		*d = Duration(time.Duration(v) * 24 * time.Hour)
		return nil
	}
	v, err := time.ParseDuration(n.Value)
	if err != nil {
		return fmt.Errorf("%q isn't a duration such as 90d or 12h", n.Value)
	}
	*d = Duration(v)
	return nil
}
