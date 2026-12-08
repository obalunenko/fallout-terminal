package mcp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// errInvalidRequestState is the error of every requestState that fails
// verification. Callers answer it with -32602 and the same message whatever
// the cause, so a client learns nothing about which check failed. Only the
// log tells the causes apart: errInvalidRequestState itself means a token
// this run did not sign, and the errors that wrap it name the other causes.
var (
	errInvalidRequestState    = errors.New("invalid requestState")
	errRequestStateExpired    = fmt.Errorf("%w: expired", errInvalidRequestState)
	errRequestStateMismatched = fmt.Errorf("%w: issued for another tool or other arguments", errInvalidRequestState)
)

// requestStatePayload is the signed content of an MRTR requestState. The short
// JSON names keep the token small; it is opaque to the client.
type requestStatePayload struct {
	ConfirmationID  string `json:"c"`
	Tool            string `json:"t"`
	ArgumentsDigest string `json:"a"`
	ExpiresAt       int64  `json:"e"`
}

// stateSigner signs and verifies the requestState that carries a pending
// confirmation through an MRTR retry. The token is
// base64url(payload ‖ HMAC-SHA256(secret, payload)). The secret lives only in
// memory, so restarting the application invalidates every outstanding token.
type stateSigner struct {
	secret [sha256.Size]byte
	now    func() time.Time
}

// newStateSigner returns a signer with a fresh 32-byte secret for this run.
func newStateSigner() (*stateSigner, error) {
	s := &stateSigner{now: time.Now}
	if _, err := rand.Read(s.secret[:]); err != nil {
		return nil, fmt.Errorf("read requestState secret: %w", err)
	}
	return s, nil
}

// sign returns the requestState for confirmation confirmationID of tool, whose
// arguments have the SHA-256 hex digest argumentsDigest. The token is refused
// from expiresAt on, truncated to whole seconds.
func (s *stateSigner) sign(confirmationID, tool, argumentsDigest string, expiresAt time.Time) (string, error) {
	payload, err := json.Marshal(requestStatePayload{
		ConfirmationID:  confirmationID,
		Tool:            tool,
		ArgumentsDigest: argumentsDigest,
		ExpiresAt:       expiresAt.Unix(),
	})
	if err != nil {
		return "", fmt.Errorf("encode requestState: %w", err)
	}
	token := append(payload, s.mac(payload)...)
	return base64.RawURLEncoding.EncodeToString(token), nil
}

// verify checks that state was signed by s, has not expired, and was issued
// for tool with arguments of digest argumentsDigest, and returns the
// confirmation ID it carries. Every failure is errInvalidRequestState or
// wraps it.
func (s *stateSigner) verify(state, tool, argumentsDigest string) (string, error) {
	token, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || len(token) <= sha256.Size {
		return "", errInvalidRequestState
	}
	payload, signature := token[:len(token)-sha256.Size], token[len(token)-sha256.Size:]
	if !hmac.Equal(signature, s.mac(payload)) {
		return "", errInvalidRequestState
	}
	var claims requestStatePayload
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errInvalidRequestState
	}
	if s.now().Unix() >= claims.ExpiresAt {
		return "", errRequestStateExpired
	}
	if claims.Tool != tool || claims.ArgumentsDigest != argumentsDigest {
		return "", errRequestStateMismatched
	}
	return claims.ConfirmationID, nil
}

// mac returns HMAC-SHA256(secret, payload).
func (s *stateSigner) mac(payload []byte) []byte {
	h := hmac.New(sha256.New, s.secret[:])
	h.Write(payload)
	return h.Sum(nil)
}
