package control

import (
	"fmt"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
)

// ClaimRefusalReason names the precondition of a GM's character claim or
// control change that the coordination state does not meet.
type ClaimRefusalReason int

// The claim refusal reasons.
const (
	// ClaimNoBroadcast: claims and control exist only during a broadcast.
	ClaimNoBroadcast ClaimRefusalReason = iota + 1
	// ClaimUnknownSession: the logical session does not exist.
	ClaimUnknownSession
	// ClaimUnknownCharacter: the roster has no such character.
	ClaimUnknownCharacter
	// ClaimSessionHasCharacter: the logical session already holds a character.
	ClaimSessionHasCharacter
	// ClaimSessionHasNoCharacter: the logical session holds no character.
	ClaimSessionHasNoCharacter
	// ClaimCharacterClaimed: another logical session holds the character.
	ClaimCharacterClaimed
	// ClaimSessionDisconnected: the logical session has no connection.
	ClaimSessionDisconnected
)

// ClaimRefusal is the coordinator's refusal of AssignCharacter,
// ReleaseCharacter, MoveCharacter, or SetActiveController. SessionID and
// CharacterID name what the unmet precondition is about.
type ClaimRefusal struct {
	Reason      ClaimRefusalReason
	SessionID   domain.LogicalSessionID
	CharacterID domain.CharacterID
}

func (refusal *ClaimRefusal) Error() string {
	switch refusal.Reason {
	case ClaimNoBroadcast:
		return "no broadcast is active"
	case ClaimUnknownSession:
		return fmt.Sprintf("logical session %q does not exist", refusal.SessionID)
	case ClaimUnknownCharacter:
		return fmt.Sprintf("character %q does not exist", refusal.CharacterID)
	case ClaimSessionHasCharacter:
		return fmt.Sprintf("logical session %q already has a character", refusal.SessionID)
	case ClaimSessionHasNoCharacter:
		return fmt.Sprintf("logical session %q has no character", refusal.SessionID)
	case ClaimCharacterClaimed:
		return fmt.Sprintf("character %q is currently claimed", refusal.CharacterID)
	case ClaimSessionDisconnected:
		return fmt.Sprintf("logical session %q is disconnected", refusal.SessionID)
	default:
		return fmt.Sprintf("claim refused for reason %d", refusal.Reason)
	}
}

// The Check functions return the *ClaimRefusal the matching coordinator
// command answers in state, or nil when the command would apply. They change
// nothing: the coordinator applies them to its state under its own lock, and
// a caller that must not ask for a change the coordinator refuses applies
// them to the snapshot it decides on.

// CheckAssignCharacter checks AssignCharacter(sessionID, characterID).
func CheckAssignCharacter(state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID, characterID domain.CharacterID) error {
	claims := claimsView{state}
	switch {
	case !claims.broadcasting():
		return &ClaimRefusal{Reason: ClaimNoBroadcast}
	case claims.session(sessionID) == nil:
		return &ClaimRefusal{Reason: ClaimUnknownSession, SessionID: sessionID}
	case !claims.inRoster(characterID):
		return &ClaimRefusal{Reason: ClaimUnknownCharacter, CharacterID: characterID}
	case claims.holdsCharacter(sessionID):
		return &ClaimRefusal{Reason: ClaimSessionHasCharacter, SessionID: sessionID}
	case claims.claimed(characterID):
		return &ClaimRefusal{Reason: ClaimCharacterClaimed, CharacterID: characterID}
	}
	return nil
}

// CheckReleaseCharacter checks ReleaseCharacter(sessionID).
func CheckReleaseCharacter(state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID) error {
	claims := claimsView{state}
	switch {
	case !claims.broadcasting():
		return &ClaimRefusal{Reason: ClaimNoBroadcast}
	case claims.session(sessionID) == nil:
		return &ClaimRefusal{Reason: ClaimUnknownSession, SessionID: sessionID}
	case !claims.holdsCharacter(sessionID):
		return &ClaimRefusal{Reason: ClaimSessionHasNoCharacter, SessionID: sessionID}
	}
	return nil
}

// CheckMoveCharacter checks MoveCharacter(characterID, toSessionID).
func CheckMoveCharacter(state *domain.MasterCoordinationState, characterID domain.CharacterID, toSessionID domain.LogicalSessionID) error {
	claims := claimsView{state}
	switch {
	case !claims.broadcasting():
		return &ClaimRefusal{Reason: ClaimNoBroadcast}
	case !claims.inRoster(characterID):
		return &ClaimRefusal{Reason: ClaimUnknownCharacter, CharacterID: characterID}
	case claims.session(toSessionID) == nil:
		return &ClaimRefusal{Reason: ClaimUnknownSession, SessionID: toSessionID}
	case claims.holdsCharacter(toSessionID):
		return &ClaimRefusal{Reason: ClaimSessionHasCharacter, SessionID: toSessionID}
	}
	return nil
}

// CheckSetActiveController checks SetActiveController(sessionID).
func CheckSetActiveController(state *domain.MasterCoordinationState, sessionID domain.LogicalSessionID) error {
	claims := claimsView{state}
	session := claims.session(sessionID)
	switch {
	case !claims.broadcasting():
		return &ClaimRefusal{Reason: ClaimNoBroadcast}
	case session == nil:
		return &ClaimRefusal{Reason: ClaimUnknownSession, SessionID: sessionID}
	case !claims.holdsCharacter(sessionID):
		return &ClaimRefusal{Reason: ClaimSessionHasNoCharacter, SessionID: sessionID}
	case !session.Connected:
		return &ClaimRefusal{Reason: ClaimSessionDisconnected, SessionID: sessionID}
	}
	return nil
}

// claimsView answers the claim preconditions from the Overseer's
// coordination projection, as the runtime indexes answer them: a claim
// counts from either side, the session's character or the roster entry's
// claimant.
type claimsView struct {
	state *domain.MasterCoordinationState
}

func (view claimsView) broadcasting() bool {
	return view.state != nil && view.state.Broadcast != nil
}

func (view claimsView) session(id domain.LogicalSessionID) *domain.MasterSessionEntry {
	if view.state == nil {
		return nil
	}
	for index := range view.state.Sessions {
		if view.state.Sessions[index].ID == id {
			return &view.state.Sessions[index]
		}
	}
	return nil
}

func (view claimsView) inRoster(id domain.CharacterID) bool {
	if view.state == nil {
		return false
	}
	for _, entry := range view.state.Roster {
		if entry.ID == id {
			return true
		}
	}
	return false
}

// holdsCharacter reports whether session id holds any character.
func (view claimsView) holdsCharacter(id domain.LogicalSessionID) bool {
	if session := view.session(id); session != nil && session.Character != nil {
		return true
	}
	if view.state == nil {
		return false
	}
	for _, entry := range view.state.Roster {
		if entry.ClaimedBySessionID != nil && *entry.ClaimedBySessionID == id {
			return true
		}
	}
	return false
}

// claimed reports whether any session holds character id.
func (view claimsView) claimed(id domain.CharacterID) bool {
	if view.state == nil {
		return false
	}
	for _, entry := range view.state.Roster {
		if entry.ID == id && entry.ClaimedBySessionID != nil {
			return true
		}
	}
	for _, session := range view.state.Sessions {
		if session.Character != nil && session.Character.ID == id {
			return true
		}
	}
	return false
}
