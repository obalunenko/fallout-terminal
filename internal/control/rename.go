package control

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// MaxFallbackNameRunes caps a logical session's fallback name, the name a
// player goes by while they hold no character.
const MaxFallbackNameRunes = 80

// RenameRefusalReason names the precondition of RenameLogicalSession that the
// fallback name or the coordination state does not meet.
type RenameRefusalReason int

// The rename refusal reasons.
const (
	// RenameBlankName: the fallback name is blank once trimmed.
	RenameBlankName RenameRefusalReason = iota + 1
	// RenameNameTooLong: the fallback name exceeds MaxFallbackNameRunes.
	RenameNameTooLong
	// RenameUnknownSession: the logical session does not exist.
	RenameUnknownSession
	// RenameNameInUse: another logical session goes by the fallback name.
	RenameNameInUse
)

// RenameRefusal is the coordinator's refusal of RenameLogicalSession.
// SessionID is the session the unmet precondition is about: the one to
// rename, or for RenameNameInUse the one that already goes by Name.
type RenameRefusal struct {
	Reason    RenameRefusalReason
	SessionID domain.LogicalSessionID
	Name      string
}

func (refusal *RenameRefusal) Error() string {
	switch refusal.Reason {
	case RenameBlankName:
		return "session fallback name must not be blank"
	case RenameNameTooLong:
		return fmt.Sprintf("session fallback name must not exceed %d characters", MaxFallbackNameRunes)
	case RenameUnknownSession:
		return fmt.Sprintf("logical session %q does not exist", refusal.SessionID)
	case RenameNameInUse:
		return fmt.Sprintf("session fallback name %q is already in use", refusal.Name)
	default:
		return fmt.Sprintf("rename refused for reason %d", refusal.Reason)
	}
}

// FallbackName returns name trimmed, as RenameLogicalSession stores it, or
// the *RenameRefusal of a blank name or one longer than MaxFallbackNameRunes.
func FallbackName(name string) (string, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return "", &RenameRefusal{Reason: RenameBlankName}
	case utf8.RuneCountInString(name) > MaxFallbackNameRunes:
		return "", &RenameRefusal{Reason: RenameNameTooLong}
	}
	return name, nil
}

// CheckRenameLogicalSession checks RenameLogicalSession(sessionID,
// fallbackName) as the Check functions of the claim commands do: it returns
// the name the command would store, or the *RenameRefusal the command answers
// in state. It changes nothing.
func CheckRenameLogicalSession(state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID, fallbackName string) (string, error) {
	name, err := FallbackName(fallbackName)
	if err != nil {
		return "", err
	}
	sessions := claimsView{state}
	if sessions.session(sessionID) == nil {
		return "", &RenameRefusal{Reason: RenameUnknownSession, SessionID: sessionID}
	}
	for _, other := range state.Sessions {
		if other.ID != sessionID && other.FallbackName == name {
			return "", &RenameRefusal{Reason: RenameNameInUse, SessionID: other.ID, Name: name}
		}
	}
	return name, nil
}
