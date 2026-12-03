package mcp

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
)

const (
	// keyPrefix makes agent access keys recognizable in configuration files
	// and to secret scanners.
	keyPrefix = "ftk_"
	// keyEntropyBytes is the number of random bytes behind each key.
	keyEntropyBytes = 32
	// bearerScheme is the HTTP authentication scheme that carries the key.
	bearerScheme = "Bearer"
)

// KeyLength is the length of an agent access key: the prefix and 43
// base64url characters, all ASCII.
const KeyLength = len(keyPrefix) + (keyEntropyBytes*8+5)/6

// ErrMalformedKey reports a value that is not an agent access key.
var ErrMalformedKey = errors.New("malformed agent access key")

// GenerateKey returns a new agent access key: "ftk_" followed by 32 bytes
// from crypto/rand in unpadded base64url.
func GenerateKey() (string, error) {
	var entropy [keyEntropyBytes]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("read agent access key entropy: %w", err)
	}
	return keyPrefix + base64.RawURLEncoding.EncodeToString(entropy[:]), nil
}

// validKey reports whether key has the shape GenerateKey produces.
func validKey(key string) bool {
	encoded, ok := strings.CutPrefix(key, keyPrefix)
	if !ok || len(key) != KeyLength {
		return false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	return err == nil && len(decoded) == keyEntropyBytes
}

// AccessVerifier admits requests that present the current agent access key.
// It keeps only the SHA-256 digest of the key, never the key itself, together
// with the key generation, which advances on every replacement so that tasks
// and confirmations can die with the key they were created under.
//
// The zero value holds no key and refuses every request. An AccessVerifier is
// safe for concurrent use and must not be copied after first use.
type AccessVerifier struct {
	current atomic.Pointer[keyDigest]
}

// keyDigest is an immutable snapshot of the accepted key. Replacing the whole
// snapshot atomically means a check never pairs one key's digest with another
// key's generation.
type keyDigest struct {
	sum        [sha256.Size]byte
	generation uint64
	// revoked is set by Revoke: the snapshot keeps the generation and
	// accepts no key.
	revoked bool
}

// SetKey makes key the only accepted key and returns its generation. The
// previous key is refused from the moment SetKey returns. Generations start
// at 1 and advance by one on each call.
func (v *AccessVerifier) SetKey(key string) (uint64, error) {
	if !validKey(key) {
		return 0, ErrMalformedKey
	}
	next := &keyDigest{sum: sha256.Sum256([]byte(key))}
	for {
		previous := v.current.Load()
		next.generation = 1
		if previous != nil {
			next.generation = previous.generation + 1
		}
		if v.current.CompareAndSwap(previous, next) {
			return next.generation, nil
		}
	}
}

// Revoke refuses every key from the moment it returns until SetKey accepts
// one again. Stopping access calls it first, so no request is admitted while
// the stop withdraws what earlier requests created. The generation is kept,
// so the next SetKey still advances it.
func (v *AccessVerifier) Revoke() {
	for {
		previous := v.current.Load()
		if previous == nil || previous.revoked {
			return
		}
		if v.current.CompareAndSwap(previous, &keyDigest{generation: previous.generation, revoked: true}) {
			return
		}
	}
}

// Generation returns the generation of the accepted key, or of the last
// revoked one, and 0 while no key has been set.
func (v *AccessVerifier) Generation() uint64 {
	current := v.current.Load()
	if current == nil {
		return 0
	}
	return current.generation
}

// Verify reports whether authorization, the value of an HTTP Authorization
// header, presents the accepted key as a bearer token, and returns the
// generation it was accepted under. The digests are compared in constant time,
// so the comparison does not reveal how much of a wrong key matched.
func (v *AccessVerifier) Verify(authorization string) (generation uint64, ok bool) {
	current := v.current.Load()
	if current == nil || current.revoked {
		return 0, false
	}
	scheme, token, found := strings.Cut(authorization, " ")
	// RFC 9110 section 11.1: the authentication scheme is case-insensitive.
	if !found || !strings.EqualFold(scheme, bearerScheme) {
		return 0, false
	}
	token = strings.TrimLeft(token, " ")
	if token == "" {
		return 0, false
	}
	presented := sha256.Sum256([]byte(token))
	if subtle.ConstantTimeCompare(presented[:], current.sum[:]) != 1 {
		return 0, false
	}
	return current.generation, true
}
