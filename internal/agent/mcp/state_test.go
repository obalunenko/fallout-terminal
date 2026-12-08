package mcp

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"
)

const (
	testConfirmationID = "c_abcdefghijklmnopqrstuvwxyz"
	testTool           = "apply_authoring_changes"
)

var (
	testNow             = time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)
	testExpiresAt       = testNow.Add(10 * time.Minute)
	testArgumentsDigest = digestHex(`{"basedOnAuthoringRevision":"7","changes":[]}`)
)

func digestHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// newTestSigner returns a signer with a fresh secret whose clock reads now.
func newTestSigner(t *testing.T, now time.Time) *stateSigner {
	t.Helper()
	s, err := newStateSigner()
	if err != nil {
		t.Fatalf("newStateSigner() error = %v", err)
	}
	s.now = func() time.Time { return now }
	return s
}

func mustSign(t *testing.T, s *stateSigner) string {
	t.Helper()
	state, err := s.sign(testConfirmationID, testTool, testArgumentsDigest, testExpiresAt)
	if err != nil {
		t.Fatalf("sign() error = %v", err)
	}
	return state
}

func mustDecode(t *testing.T, state string) []byte {
	t.Helper()
	token, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil {
		t.Fatalf("requestState %q is not unpadded base64url: %v", state, err)
	}
	return token
}

func TestRequestStateRoundTrip(t *testing.T) {
	s := newTestSigner(t, testNow)
	state := mustSign(t, s)

	got, err := s.verify(state, testTool, testArgumentsDigest)
	if err != nil {
		t.Fatalf("verify() error = %v", err)
	}
	if got != testConfirmationID {
		t.Errorf("verify() confirmation ID = %q, want %q", got, testConfirmationID)
	}

	token := mustDecode(t, state)
	payload := token[:len(token)-sha256.Size]
	want := `{"c":"` + testConfirmationID + `","t":"` + testTool + `","a":"` + testArgumentsDigest + `","e":` +
		jsonNumber(testExpiresAt.Unix()) + `}`
	if string(payload) != want {
		t.Errorf("signed payload = %s, want %s", payload, want)
	}
}

func jsonNumber(n int64) string {
	return strconv.FormatInt(n, 10)
}

func TestRequestStateRefusals(t *testing.T) {
	s := newTestSigner(t, testNow)
	state := mustSign(t, s)
	token := mustDecode(t, state)
	payloadEnd := len(token) - sha256.Size

	// forge re-encodes token after edit has changed a copy of it.
	forge := func(edit func(token []byte) []byte) string {
		return base64.RawURLEncoding.EncodeToString(edit(bytes.Clone(token)))
	}
	// at returns s with the same secret and a clock that reads now.
	at := func(now time.Time) *stateSigner {
		shifted := *s
		shifted.now = func() time.Time { return now }
		return &shifted
	}
	// resign signs payload with s's secret, as only the server can.
	resign := func(payload string) string {
		return base64.RawURLEncoding.EncodeToString(append([]byte(payload), s.mac([]byte(payload))...))
	}
	otherDigest := digestHex(`{"basedOnAuthoringRevision":"8","changes":[]}`)
	expiry := []byte(jsonNumber(testExpiresAt.Unix()))
	laterExpiry := []byte(jsonNumber(testExpiresAt.Add(time.Hour).Unix()))

	tests := []struct {
		name            string
		verifier        *stateSigner
		state           string
		tool            string
		argumentsDigest string
		// want is the logged cause; nil means errInvalidRequestState.
		want error
	}{
		{
			name:     "tampered payload",
			verifier: s,
			state: forge(func(b []byte) []byte {
				b[5] ^= 0x01
				return b
			}),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:     "tampered expiry",
			verifier: at(testExpiresAt.Add(time.Minute)),
			state: forge(func(b []byte) []byte {
				return append(bytes.Replace(b[:payloadEnd], expiry, laterExpiry, 1), b[payloadEnd:]...)
			}),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:     "tampered MAC",
			verifier: s,
			state: forge(func(b []byte) []byte {
				b[len(b)-1] ^= 0x80
				return b
			}),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "truncated MAC",
			verifier:        s,
			state:           forge(func(b []byte) []byte { return b[:len(b)-1] }),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "MAC only",
			verifier:        s,
			state:           forge(func(b []byte) []byte { return b[payloadEnd:] }),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "payload only",
			verifier:        s,
			state:           forge(func(b []byte) []byte { return b[:payloadEnd] }),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "expired",
			verifier:        at(testExpiresAt.Add(time.Second)),
			state:           state,
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
			want:            errRequestStateExpired,
		},
		{
			name:            "tool mismatch",
			verifier:        s,
			state:           state,
			tool:            "perform_live_action",
			argumentsDigest: testArgumentsDigest,
			want:            errRequestStateMismatched,
		},
		{
			name:            "argument mismatch",
			verifier:        s,
			state:           state,
			tool:            testTool,
			argumentsDigest: otherDigest,
			want:            errRequestStateMismatched,
		},
		{
			name:            "wrong secret",
			verifier:        newTestSigner(t, testNow),
			state:           state,
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "malformed base64",
			verifier:        s,
			state:           state[:10] + "*" + state[11:],
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "padded base64",
			verifier:        s,
			state:           base64.URLEncoding.EncodeToString(append(bytes.Clone(token), 0)),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "empty",
			verifier:        s,
			state:           "",
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
		{
			name:            "valid MAC over a non-JSON payload",
			verifier:        s,
			state:           resign("not json"),
			tool:            testTool,
			argumentsDigest: testArgumentsDigest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.verifier.verify(tt.state, tt.tool, tt.argumentsDigest)
			want := tt.want
			if want == nil {
				want = errInvalidRequestState
			}
			if err != want || !errors.Is(err, errInvalidRequestState) {
				t.Fatalf("verify() error = %v, want exactly %v", err, want)
			}
			if got != "" {
				t.Errorf("verify() confirmation ID = %q on refusal, want empty", got)
			}
		})
	}
}

func TestRequestStateExpiryIsExclusive(t *testing.T) {
	s := newTestSigner(t, testExpiresAt.Add(-time.Nanosecond))
	if _, err := s.verify(mustSign(t, s), testTool, testArgumentsDigest); err != nil {
		t.Fatalf("verify() just before the expiry error = %v, want nil", err)
	}
	s.now = func() time.Time { return testExpiresAt }
	if _, err := s.verify(mustSign(t, s), testTool, testArgumentsDigest); !errors.Is(err, errInvalidRequestState) {
		t.Fatalf("verify() at the expiry error = %v, want errInvalidRequestState", err)
	}
}

func TestStateSignersHaveDistinctSecrets(t *testing.T) {
	first := newTestSigner(t, testNow)
	second := newTestSigner(t, testNow)
	if first.secret == second.secret {
		t.Fatal("two signers share a secret, want a fresh secret per run")
	}
	if first.secret == ([sha256.Size]byte{}) {
		t.Fatal("signer secret is all zero")
	}
}
