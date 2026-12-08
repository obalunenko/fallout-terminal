package mcp

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
)

var keyPattern = regexp.MustCompile(`^ftk_[A-Za-z0-9_-]{43}$`)

func mustGenerateKey(t *testing.T) string {
	t.Helper()
	key, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey() error = %v", err)
	}
	return key
}

func mustSetKey(t *testing.T, v *AccessVerifier, key string) uint64 {
	t.Helper()
	generation, err := v.SetKey(key)
	if err != nil {
		t.Fatalf("SetKey(%q) error = %v", key, err)
	}
	return generation
}

func TestGenerateKeyFormat(t *testing.T) {
	if KeyLength != 47 {
		t.Fatalf("KeyLength = %d, want 47", KeyLength)
	}
	seen := make(map[string]bool)
	for range 64 {
		key := mustGenerateKey(t)
		if len(key) != KeyLength {
			t.Fatalf("GenerateKey() length = %d, want %d", len(key), KeyLength)
		}
		if !keyPattern.MatchString(key) {
			t.Fatalf("GenerateKey() = %q, want ftk_ followed by 43 base64url characters", key)
		}
		decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(key, "ftk_"))
		if err != nil || len(decoded) != 32 {
			t.Fatalf("GenerateKey() payload decodes to %d bytes, error %v; want 32 bytes", len(decoded), err)
		}
		if seen[key] {
			t.Fatalf("GenerateKey() repeated %q", key)
		}
		seen[key] = true
	}
}

func TestAccessVerifierVerify(t *testing.T) {
	key := mustGenerateKey(t)
	other := mustGenerateKey(t)
	var v AccessVerifier
	generation := mustSetKey(t, &v, key)
	if generation != 1 {
		t.Fatalf("first SetKey() generation = %d, want 1", generation)
	}

	tests := []struct {
		name          string
		authorization string
		wantOK        bool
	}{
		{name: "current key", authorization: "Bearer " + key, wantOK: true},
		{name: "case-insensitive scheme", authorization: "bearer " + key, wantOK: true},
		{name: "extra spaces before token", authorization: "Bearer   " + key, wantOK: true},
		{name: "wrong key", authorization: "Bearer " + other},
		{name: "key prefix only", authorization: "Bearer " + key[:len(key)-1]},
		{name: "key with suffix", authorization: "Bearer " + key + "x"},
		{name: "empty header", authorization: ""},
		{name: "empty token", authorization: "Bearer "},
		{name: "scheme only", authorization: "Bearer"},
		{name: "missing scheme", authorization: key},
		{name: "other scheme", authorization: "Basic " + key},
		{name: "scheme glued to token", authorization: "Bearer" + key},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotGeneration, gotOK := v.Verify(tt.authorization)
			if gotOK != tt.wantOK {
				t.Fatalf("Verify(%q) ok = %t, want %t", tt.authorization, gotOK, tt.wantOK)
			}
			wantGeneration := uint64(0)
			if tt.wantOK {
				wantGeneration = 1
			}
			if gotGeneration != wantGeneration {
				t.Errorf("Verify(%q) generation = %d, want %d", tt.authorization, gotGeneration, wantGeneration)
			}
		})
	}
}

func TestAccessVerifierWithoutKeyRefusesEverything(t *testing.T) {
	var v AccessVerifier
	key := mustGenerateKey(t)
	for _, authorization := range []string{"", "Bearer ", "Bearer " + key} {
		if generation, ok := v.Verify(authorization); ok || generation != 0 {
			t.Errorf("Verify(%q) without a key = (%d, %t), want (0, false)", authorization, generation, ok)
		}
	}
	if got := v.Generation(); got != 0 {
		t.Errorf("Generation() without a key = %d, want 0", got)
	}
}

func TestAccessVerifierSetKeyRejectsMalformedKeys(t *testing.T) {
	valid := mustGenerateKey(t)
	tests := []struct {
		name string
		key  string
	}{
		{name: "empty", key: ""},
		{name: "prefix only", key: "ftk_"},
		{name: "missing prefix", key: strings.TrimPrefix(valid, "ftk_")},
		{name: "wrong prefix", key: "ftx_" + strings.TrimPrefix(valid, "ftk_")},
		{name: "too short", key: valid[:len(valid)-1]},
		{name: "too long", key: valid + "A"},
		{name: "standard base64 alphabet", key: "ftk_" + strings.Repeat("+", 43)},
		{name: "padding", key: valid[:len(valid)-1] + "="},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var v AccessVerifier
			if _, err := v.SetKey(tt.key); !errors.Is(err, ErrMalformedKey) {
				t.Fatalf("SetKey(%q) error = %v, want ErrMalformedKey", tt.key, err)
			}
			if got := v.Generation(); got != 0 {
				t.Errorf("Generation() after a refused key = %d, want 0", got)
			}
		})
	}
}

func TestAccessVerifierReplacementRevokesOldKeyAtOnce(t *testing.T) {
	oldKey := mustGenerateKey(t)
	newKey := mustGenerateKey(t)
	var v AccessVerifier
	mustSetKey(t, &v, oldKey)

	generation := mustSetKey(t, &v, newKey)
	if generation != 2 {
		t.Fatalf("replacement SetKey() generation = %d, want 2", generation)
	}
	if got := v.Generation(); got != 2 {
		t.Fatalf("Generation() = %d, want 2", got)
	}
	if _, ok := v.Verify("Bearer " + oldKey); ok {
		t.Error("Verify(old key) after replacement = true, want false")
	}
	if got, ok := v.Verify("Bearer " + newKey); !ok || got != 2 {
		t.Errorf("Verify(new key) = (%d, %t), want (2, true)", got, ok)
	}

	// Setting the same key again still starts a new generation.
	if got := mustSetKey(t, &v, newKey); got != 3 {
		t.Errorf("SetKey(same key) generation = %d, want 3", got)
	}
}

func TestAccessVerifierRevokeRefusesTheKeyUntilTheNextSetKey(t *testing.T) {
	key := mustGenerateKey(t)
	var v AccessVerifier
	v.Revoke() // without a key it changes nothing
	if got := v.Generation(); got != 0 {
		t.Fatalf("Generation() after Revoke without a key = %d, want 0", got)
	}
	mustSetKey(t, &v, key)

	v.Revoke()
	v.Revoke()

	if generation, ok := v.Verify("Bearer " + key); ok || generation != 0 {
		t.Errorf("Verify(key) after Revoke = (%d, %t), want (0, false)", generation, ok)
	}
	if got := v.Generation(); got != 1 {
		t.Errorf("Generation() after Revoke = %d, want 1: revoking keeps the generation", got)
	}
	if got := mustSetKey(t, &v, key); got != 2 {
		t.Errorf("SetKey() after Revoke generation = %d, want 2", got)
	}
	if got, ok := v.Verify("Bearer " + key); !ok || got != 2 {
		t.Errorf("Verify(key) after SetKey = (%d, %t), want (2, true)", got, ok)
	}
}

func TestAccessVerifierConcurrentVerifyDuringSwap(t *testing.T) {
	const swaps = 200
	keys := make([]string, swaps+1)
	for i := range keys {
		keys[i] = mustGenerateKey(t)
	}
	var v AccessVerifier
	mustSetKey(t, &v, keys[0])

	const readerCount = 8
	var (
		done    = make(chan struct{})
		ready   sync.WaitGroup
		readers sync.WaitGroup
	)
	ready.Add(readerCount)
	for range readerCount {
		readers.Go(func() {
			ready.Done()
			readAccessVerifierUntilDone(t, &v, keys, done)
		})
	}

	ready.Wait()
	for i := 1; i <= swaps; i++ {
		if got := mustSetKey(t, &v, keys[i]); got != uint64(i)+1 {
			t.Errorf("SetKey(keys[%d]) generation = %d, want %d", i, got, i+1)
		}
		if _, ok := v.Verify("Bearer " + keys[i-1]); ok {
			t.Errorf("Verify(keys[%d]) after its replacement = true, want false", i-1)
		}
	}
	close(done)
	readers.Wait()

	var writers sync.WaitGroup
	for range 16 {
		writers.Go(func() {
			if _, err := v.SetKey(keys[0]); err != nil {
				t.Errorf("concurrent SetKey() error = %v", err)
			}
		})
	}
	writers.Wait()
	if got, want := v.Generation(), uint64(swaps+1+16); got != want {
		t.Errorf("Generation() after concurrent replacements = %d, want %d", got, want)
	}
}

// readAccessVerifierUntilDone reads v until done closes, as a request does
// while keys[i] is swapped in as generation i+1. It reports the first
// generation that goes back and the first key accepted under another
// generation, and stops there.
func readAccessVerifierUntilDone(t *testing.T, v *AccessVerifier, keys []string, done <-chan struct{}) {
	t.Helper()
	lastGeneration := uint64(0)
	for {
		select {
		case <-done:
			return
		default:
		}
		generation := v.Generation()
		if generation < lastGeneration {
			t.Errorf("Generation() went back from %d to %d", lastGeneration, generation)
			return
		}
		lastGeneration = generation
		// The accepted key belongs to the generation it reports.
		for i, key := range keys {
			if got, ok := v.Verify("Bearer " + key); ok && got != uint64(i)+1 {
				t.Errorf("Verify(keys[%d]) generation = %d, want %d", i, got, i+1)
				return
			}
		}
	}
}
