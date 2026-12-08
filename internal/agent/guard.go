package agent

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

// GuardKind names the state a dependency guard watches (data-model.md
// DependencyGuard.kind).
type GuardKind string

// The dependency guard kinds.
const (
	GuardAuthoring    GuardKind = "AUTHORING"
	GuardGroups       GuardKind = "GROUPS"
	GuardFacility     GuardKind = "FACILITY"
	GuardScene        GuardKind = "SCENE"
	GuardRequest      GuardKind = "REQUEST"
	GuardBroadcast    GuardKind = "BROADCAST"
	GuardRoster       GuardKind = "ROSTER"
	GuardSessions     GuardKind = "SESSIONS"
	GuardCommandState GuardKind = "COMMAND_STATE"
	GuardHack         GuardKind = "HACK"
	GuardFile         GuardKind = "FILE"
)

// maxCoordinationRetries bounds RetryCoordination (research R7).
const maxCoordinationRetries = 3

// ErrCoordinationStale reports that App refused a call only because the
// coordination revision it was given had moved on. Calls made through
// RetryCoordination return it for that refusal.
var ErrCoordinationStale = errors.New("agent: coordination revision changed")

// DependencyGuard scopes staleness to the state one action depends on
// (FR-029, research R7). It captures that state when the call arrives. The
// confirmation engine withdraws a pending confirmation when its guard fails
// on a published state, and refuses it as STALE when the guard fails right
// before the App call.
//
// Player navigation and hacking moves advance only the coordination revision,
// which no guard compares, so they never make an action stale unless they
// change the guarded state itself.
//
// The zero DependencyGuard watches nothing and always holds.
type DependencyGuard struct {
	kind GuardKind
	// expect is the captured fingerprint; fingerprint computes the current one.
	expect      string
	fingerprint func(Snapshot) string
	// captured holds the revisions the App call takes as captured.
	captured AppRevisions
	// currentCoordination makes AppRevisions pass the current coordination
	// revision.
	currentCoordination bool
	// stat and stamp serve the FILE kind, which watches the file system
	// instead of the snapshot.
	stat  func() (FileStamp, error)
	stamp FileStamp
	// also are further guards that must hold too; see And.
	also []DependencyGuard
}

// AppRevisions are the revision arguments an App call takes at apply time.
// Zero means the call takes no such argument.
type AppRevisions struct {
	// Document is the Snapshot.Document the call was decided on; App refuses
	// the call when another document is open.
	Document     uint64
	Session      uint64
	Authoring    uint64
	Facility     uint64
	Coordination uint64
}

// FileStamp identifies the content of a file for a FILE guard.
type FileStamp struct {
	Exists  bool
	Size    int64
	ModTime time.Time
}

func (stamp FileStamp) equal(other FileStamp) bool {
	return stamp.Exists == other.Exists && stamp.Size == other.Size && stamp.ModTime.Equal(other.ModTime)
}

// Kind returns the guard's kind, or "" for the zero guard.
func (g DependencyGuard) Kind() GuardKind {
	return g.kind
}

// Holds reports whether the guarded state is unchanged in current. A FILE
// guard ignores current and stats its file; a failed stat counts as changed.
func (g DependencyGuard) Holds(current Snapshot) bool {
	switch {
	case g.stat != nil:
		stamp, err := g.stat()
		if err != nil || !stamp.equal(g.stamp) {
			return false
		}
	case g.fingerprint != nil:
		if g.fingerprint(current) != g.expect {
			return false
		}
	}
	for _, other := range g.also {
		if !other.Holds(current) {
			return false
		}
	}
	return true
}

// watchesFile reports whether g, or a guard it joins, watches a file, whose
// changes no state publication announces.
func (g DependencyGuard) watchesFile() bool {
	return g.stat != nil || slices.ContainsFunc(g.also, DependencyGuard.watchesFile)
}

// And returns a guard that holds while g and every one of others hold, for
// an action that depends on several states, such as creating a session over
// an existing file while another session is open. It keeps g's kind and App
// revisions.
func (g DependencyGuard) And(others ...DependencyGuard) DependencyGuard {
	g.also = append(slices.Clone(g.also), others...)
	return g
}

// Through returns g read through view: it holds on a state while g holds on
// view of it. A later action of a batch is described and guarded on the
// state the earlier ones are foreseen to leave, so while the batch waits its
// guard reads the current state as they would leave it.
func (g DependencyGuard) Through(view func(Snapshot) Snapshot) DependencyGuard {
	if fingerprint := g.fingerprint; fingerprint != nil {
		g.fingerprint = func(s Snapshot) string { return fingerprint(view(s)) }
	}
	g.also = slices.Clone(g.also)
	for index := range g.also {
		g.also[index] = g.also[index].Through(view)
	}
	return g
}

// AppRevisions returns the revision arguments for the App call at apply time
// (data-model.md DependencyGuard table): the captured authoring, session, and
// facility revisions, and the current coordination revision for GROUPS and
// ROSTER.
func (g DependencyGuard) AppRevisions(current Snapshot) AppRevisions {
	revisions := g.captured
	if g.currentCoordination {
		revisions.Coordination = current.CoordinationRevision()
	}
	return revisions
}

func formatRevision(revision uint64) string {
	return strconv.FormatUint(revision, 10)
}

// AuthoringGuard holds while the authoring revision equals the one the call
// is based on. The App call takes it as expected_authoring_revision.
func AuthoringGuard(authoringRevision uint64) DependencyGuard {
	return DependencyGuard{
		kind:        GuardAuthoring,
		expect:      formatRevision(authoringRevision),
		fingerprint: func(s Snapshot) string { return formatRevision(s.AuthoringRevision) },
		captured:    AppRevisions{Authoring: authoringRevision},
	}
}

// documentRevisions formats revisions of the open document together with
// the document itself: a session revision restarts with every document, and
// a facility revision is stored in the file, so a copy of the session shares
// both.
func documentRevisions(document uint64, revisions ...uint64) string {
	parts := make([]string, 0, len(revisions)+1)
	parts = append(parts, formatRevision(document))
	for _, revision := range revisions {
		parts = append(parts, formatRevision(revision))
	}
	return strings.Join(parts, "/")
}

// GroupsGuard holds while the open document and its session revision are
// the ones the call is based on. The App call takes both with the current
// coordination revision; see RetryCoordination.
func GroupsGuard(document, sessionRevision uint64) DependencyGuard {
	return DependencyGuard{
		kind:                GuardGroups,
		expect:              documentRevisions(document, sessionRevision),
		fingerprint:         func(s Snapshot) string { return documentRevisions(s.Document, s.SessionRevision) },
		captured:            AppRevisions{Document: document, Session: sessionRevision},
		currentCoordination: true,
	}
}

// FacilityGuard holds while the open document and its facility revision are
// the ones the call is based on. Authored edits and play on the same
// document leave it valid. The App call takes both, the facility revision as
// expected_facility_revision.
func FacilityGuard(document, facilityRevision uint64) DependencyGuard {
	return DependencyGuard{
		kind:        GuardFacility,
		expect:      documentRevisions(document, facilityRevision),
		fingerprint: func(s Snapshot) string { return documentRevisions(s.Document, s.FacilityRevision()) },
		captured:    AppRevisions{Document: document, Facility: facilityRevision},
	}
}

// SceneGuard holds while the open document and both its session and its
// facility revisions are the ones the call is based on. The App call takes
// all three.
func SceneGuard(document, sessionRevision, facilityRevision uint64) DependencyGuard {
	return DependencyGuard{
		kind:   GuardScene,
		expect: documentRevisions(document, sessionRevision, facilityRevision),
		fingerprint: func(s Snapshot) string {
			return documentRevisions(s.Document, s.SessionRevision, s.FacilityRevision())
		},
		captured: AppRevisions{Document: document, Session: sessionRevision, Facility: facilityRevision},
	}
}

// checkBasedOnDocument refuses as STALE, before the GM is asked, a request
// based on a document other than the one open in current: two copies of one
// session share their revisions, so only the document Claude read tells
// them apart (FR-029). A request without based_on_document is bound to the
// document open when it arrives.
func checkBasedOnDocument(based *uint64, current Snapshot) error {
	if based == nil || *based == current.Document {
		return nil
	}
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		"После чтения открыт другой документ: вызов опирается на документ %d, а открыт документ %d. "+
			"Ничего не изменено. Перечитайте состояние и повторите.", *based, current.Document)
}

// RequestGuard holds while the player request requestID is waiting for a
// decision in the broadcast that runs in captured. It never holds for a
// request that is not waiting.
func RequestGuard(captured Snapshot, requestID string) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		return string(s.BroadcastID()) + "/" + strconv.FormatBool(pendingRequest(s, requestID))
	}
	return DependencyGuard{
		kind:        GuardRequest,
		expect:      string(captured.BroadcastID()) + "/true",
		fingerprint: fingerprint,
	}
}

func pendingRequest(s Snapshot, requestID string) bool {
	if s.Coordination == nil {
		return false
	}
	if pending := s.Coordination.PendingCommandExecution; pending != nil && pending.RequestID == requestID {
		return true
	}
	pending := s.Coordination.PendingTerminalNavigation
	return pending != nil && pending.RequestID == requestID
}

// BroadcastGuard holds while the broadcast (or its absence) and the active
// terminal are the ones in captured. A player request that arrives or is
// decided changes neither, so it leaves the guard valid (FR-029).
func BroadcastGuard(captured Snapshot) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		return string(s.BroadcastID()) + "/" + s.ActiveTerminalID()
	}
	return DependencyGuard{kind: GuardBroadcast, expect: fingerprint(captured), fingerprint: fingerprint}
}

// BroadcastSourceGuard holds while the document and the player
// configuration a broadcast would start with are the ones in captured: the
// same opening of the session, and the same player configuration file with
// the same load status. It joins a BROADCAST guard (see And) for starting
// the broadcast, so a session or player configuration the GM opens, creates,
// or unlinks meanwhile withdraws the confirmation (FR-037). It has the
// BROADCAST kind.
func BroadcastSourceGuard(captured Snapshot) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		status := ""
		if s.Coordination != nil && s.Coordination.PlayerConfig != nil {
			status = s.Coordination.PlayerConfig.Status
		}
		return fmt.Sprintf("%d/%q/%q", s.Document, s.PlayerConfigPath(), status)
	}
	return DependencyGuard{kind: GuardBroadcast, expect: fingerprint(captured), fingerprint: fingerprint}
}

// ReturnRouteGuard holds while the players' «НАЗАД» return route is the one in
// captured. It joins a BROADCAST guard (see And) for an action that drops the
// route, whose confirmation names it. It has the BROADCAST kind.
func ReturnRouteGuard(captured Snapshot) DependencyGuard {
	fingerprint := func(s Snapshot) string { return fmt.Sprintf("%q", s.ReturnRoute) }
	return DependencyGuard{kind: GuardBroadcast, expect: fingerprint(captured), fingerprint: fingerprint}
}

// RosterGuard holds while the player configuration of captured is loaded
// with captured's roster digest. Two configurations can hold the same
// roster, so the digest alone would let a change decided on one apply to
// another opened meanwhile (FR-036). The App call takes the current
// coordination revision; see RetryCoordination. Opening another
// configuration commits a new coordination revision, so App refuses a call
// whose revision was read before it opened.
func RosterGuard(captured Snapshot) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		return strconv.Quote(s.PlayerConfigPath()) + "/" + s.RosterDigest()
	}
	return DependencyGuard{
		kind:                GuardRoster,
		expect:              fingerprint(captured),
		fingerprint:         fingerprint,
		currentCoordination: true,
	}
}

// SessionsGuard holds while the logical sessions ids keep their connection,
// character, and name, and the controller stays the one in captured.
func SessionsGuard(captured Snapshot, ids ...domain.LogicalSessionID) DependencyGuard {
	ids = slices.Clone(ids)
	slices.Sort(ids)
	fingerprint := func(s Snapshot) string {
		var b strings.Builder
		fmt.Fprintf(&b, "controller=%s", s.ControllerSessionID())
		for _, id := range ids {
			b.WriteString(";" + sessionFingerprint(s, id))
		}
		return b.String()
	}
	return DependencyGuard{kind: GuardSessions, expect: fingerprint(captured), fingerprint: fingerprint}
}

func sessionFingerprint(s Snapshot, id domain.LogicalSessionID) string {
	if s.Coordination != nil {
		for _, session := range s.Coordination.Sessions {
			if session.ID != id {
				continue
			}
			character := domain.CharacterID("")
			if session.Character != nil {
				character = session.Character.ID
			}
			return fmt.Sprintf("%s=%t/%s/%q", id, session.Connected, character, session.FallbackName)
		}
	}
	return string(id) + "=absent"
}

// FallbackNameGuard holds while whether a logical session other than id goes
// by name stays as in captured. It joins a SESSIONS guard (see And) for
// renaming id to name, which the coordinator refuses once another player goes
// by name: a player who joins and gets it as the next fallback name, or one
// another client renames (FR-036). A rename of a third player to another name
// leaves it valid. It has the SESSIONS kind.
func FallbackNameGuard(captured Snapshot, id domain.LogicalSessionID, name string) DependencyGuard {
	fingerprint := func(s Snapshot) string { return strconv.FormatBool(nameTaken(s, id, name)) }
	return DependencyGuard{kind: GuardSessions, expect: fingerprint(captured), fingerprint: fingerprint}
}

// nameTaken reports whether a logical session other than id goes by name, as
// the coordinator's rename check compares names.
func nameTaken(s Snapshot, id domain.LogicalSessionID, name string) bool {
	return s.Coordination != nil && slices.ContainsFunc(s.Coordination.Sessions, func(session domain.MasterSessionEntry) bool {
		return session.ID != id && session.FallbackName == name
	})
}

// ClaimGuard holds while character id keeps the holder it has in captured:
// the same logical session, or none. It joins a SESSIONS guard (see And) for
// an action that describes a character's holder, which can change through a
// player who is not involved, such as one who picks a free character
// (FR-036). It has the SESSIONS kind.
func ClaimGuard(captured Snapshot, id domain.CharacterID) DependencyGuard {
	fingerprint := func(s Snapshot) string { return claimFingerprint(s, id) }
	return DependencyGuard{kind: GuardSessions, expect: fingerprint(captured), fingerprint: fingerprint}
}

// claimFingerprint names the holders of character id from both sides of the
// claim, the roster entry's claimant and the sessions holding it, as the
// coordinator's own checks count a claim from either side.
func claimFingerprint(s Snapshot, id domain.CharacterID) string {
	var holders []string
	if s.Coordination != nil {
		for _, entry := range s.Coordination.Roster {
			if entry.ID == id && entry.ClaimedBySessionID != nil {
				holders = append(holders, "roster:"+string(*entry.ClaimedBySessionID))
			}
		}
		for _, session := range s.Coordination.Sessions {
			if session.Character != nil && session.Character.ID == id {
				holders = append(holders, "session:"+string(session.ID))
			}
		}
	}
	return string(id) + "=" + strings.Join(holders, ",")
}

// CommandStateGuard holds while the open document is the one in captured
// and its command commandID of terminal terminalID keeps the presence or
// absence of its execution state it has there. A copy of the session holds
// the same command states, so the guard compares the document too. The App
// call takes the captured document.
func CommandStateGuard(captured Snapshot, terminalID, commandID string) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		return formatRevision(s.Document) + "/" + strconv.FormatBool(hasCommandState(s, terminalID, commandID))
	}
	return DependencyGuard{
		kind:        GuardCommandState,
		expect:      fingerprint(captured),
		fingerprint: fingerprint,
		captured:    AppRevisions{Document: captured.Document},
	}
}

func hasCommandState(s Snapshot, terminalID, commandID string) bool {
	if s.Session == nil {
		return false
	}
	for _, terminal := range s.Session.Terminals {
		if terminal.ID == terminalID {
			_, ok := terminal.CommandStates[commandID]
			return ok
		}
	}
	return false
}

// HackGuard holds while the active terminal, its hacking puzzle, and the
// puzzle's stage are the ones in captured. A puzzle solved or locked out
// meanwhile, by the players or the GM, keeps its identity, yet the action
// decided on its earlier stage no longer fits it (FR-037).
func HackGuard(captured Snapshot) DependencyGuard {
	fingerprint := func(s Snapshot) string {
		hack := s.Hack()
		return hack.TerminalID + "/" + hack.PuzzleID + "/" + strconv.Itoa(int(hack.Stage))
	}
	return DependencyGuard{kind: GuardHack, expect: fingerprint(captured), fingerprint: fingerprint}
}

// UnfinishedHackGuard holds while whether showing terminal targetID (""
// clears the screen) leaves an unfinished hack behind stays as in captured.
// It joins the BROADCAST guard of a terminal change asked without
// on_existing_progress, which only a change that leaves no unfinished hack
// can apply: the coordinator asks about an unfinished hack in the same
// commit that cancels the waiting player request and drops the «НАЗАД» route
// (FR-036). A guess that advances, solves, or locks out the puzzle leaves it
// valid; a new puzzle in progress does not. It has the BROADCAST kind.
func UnfinishedHackGuard(captured Snapshot, targetID string) DependencyGuard {
	fingerprint := func(s Snapshot) string { return strconv.FormatBool(leavesUnfinishedHack(s, targetID)) }
	return DependencyGuard{kind: GuardBroadcast, expect: fingerprint(captured), fingerprint: fingerprint}
}

// leavesUnfinishedHack reports whether showing terminal targetID ("" clears
// the screen) leaves the active terminal with a puzzle in progress, about
// which the coordinator then asks the GM (DECISION_REQUIRED).
func leavesUnfinishedHack(s Snapshot, targetID string) bool {
	active := s.ActiveTerminalID()
	return active != "" && active != targetID && s.PuzzleID != "" && s.PuzzleStage == PuzzleInProgress
}

// FileGuard holds while stat reports the file as stamp: the same existence,
// size, and modification time.
func FileGuard(stamp FileStamp, stat func() (FileStamp, error)) DependencyGuard {
	return DependencyGuard{kind: GuardFile, stat: stat, stamp: stamp}
}

// RetryCoordination runs an App call that takes the coordination revision,
// such as character changes and terminal-group replacement (research R7). It
// passes the current coordination revision and, while call returns
// ErrCoordinationStale and guard still holds on a fresh snapshot, retries at
// most three times. A player who navigates meanwhile therefore does not make
// the action stale.
//
// It returns a STALE refusal when guard fails or the retries run out, and any
// other error from call unchanged.
func RetryCoordination[T any](guard DependencyGuard, snapshot func() Snapshot, call func(coordinationRevision uint64) (T, error)) (T, error) {
	var zero T
	for range maxCoordinationRetries + 1 {
		current := snapshot()
		if !guard.Holds(current) {
			return zero, errGuardStale()
		}
		result, err := call(current.CoordinationRevision())
		if !errors.Is(err, ErrCoordinationStale) {
			return result, err
		}
	}
	return zero, errGuardStale()
}

func errGuardStale() error {
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_STALE,
		"Состояние, от которого зависит действие, изменилось; ничего не применено. Перечитайте состояние и повторите.")
}
