// Package digest reads the checksums that requests and rules name files by.
package digest

import (
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"strings"
)

// The algorithms a source can offer its files' checksums in.
const (
	SHA1   = "sha1"
	SHA256 = "sha256"
	SHA512 = "sha512"
)

var algorithms = map[string]func() hash.Hash{SHA1: sha1.New, SHA256: sha256.New, SHA512: sha512.New}

// A Digest is a checked checksum: its algorithm and lowercase hex.
type Digest struct{ Algorithm, Hex string }

// Known reports whether the algorithm is one of the three.
func Known(algorithm string) bool { return algorithms[algorithm] != nil }

// Parse reads "<algorithm>:<lowercase hex>".
func Parse(s string) (Digest, error) {
	algorithm, sum, _ := strings.Cut(s, ":")
	h := algorithms[algorithm]
	if h == nil {
		return Digest{}, errors.New("a checksum is sha1, sha256 or sha512, a colon and its lowercase hex")
	}
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != h().Size() || strings.ToLower(sum) != sum {
		return Digest{}, fmt.Errorf("the checksum isn't a lowercase %s in hex", algorithm)
	}
	return Digest{algorithm, sum}, nil
}

func (d Digest) String() string { return d.Algorithm + ":" + d.Hex }

// New returns the hash that a file with the digest is checked by.
func (d Digest) New() hash.Hash { return algorithms[d.Algorithm]() }

// Matches reports whether h saw exactly the bytes with the digest.
func (d Digest) Matches(h hash.Hash) bool { return hex.EncodeToString(h.Sum(nil)) == d.Hex }
