package agent

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// Overseer is the agent's only route to application behavior (research R7).
// The root composition implements it over *App, so every agent operation
// shares the Overseer's locks, validation, publication, persistence, and
// logging. Each story extends it with the App calls its tools need.
//
// Every method that changes state takes the call's context: App refuses
// the change, and changes nothing, when ctx has ended by the time the change
// holds the Overseer's command lock, so a call cancelled or cut off by a
// stop of access never applies afterwards (FR-007).
type Overseer interface {
	// CheckSession runs App.CheckSession on the canonical session and player
	// configuration. It never changes state.
	CheckSession() SessionCheck
	// Snapshot returns the current runtime state. Neither the returned value
	// nor anything it points to may change afterwards.
	Snapshot() Snapshot
	// PlayView returns what the players of the running broadcast see on the
	// active terminal: the coordinator's projection of the terminal and the
	// players' navigation, as App.GetRuntimeStatus and the live state show
	// them, and the hacking progress the Overseer shows, without words,
	// answer, or log (FR-012), even when no player holds a character. It
	// returns the zero PlayView when no terminal is active. It never changes
	// state.
	PlayView() PlayView
	// Status returns the application state get_status reports beyond the
	// Snapshot: the open session's path and public access in redacted form,
	// as App.GetRuntimeStatus and App.GetPublicAccess show them. It never
	// returns a secret (FR-013).
	Status() Status
	// DescribePresentation runs App.DescribePresentation: what players see
	// of every terminal of the open session, the Overseer's «Предпросмотр».
	// A non-zero expectedAuthoringRevision refuses an explanation of other
	// edits as stale. It never changes state.
	DescribePresentation(expectedAuthoringRevision uint64) *privatev1.DescribePresentationResult
	// PreviewFacility runs App.PreviewFacility: one terminal now and under
	// one device-state or fault override. It never changes state.
	PreviewFacility(request *privatev1.PreviewFacilityRequest) *privatev1.PreviewFacilityResult
	// InspectFacilityDependencies runs App.InspectFacilityDependencies: what
	// refers to one facility entity. It never changes state.
	InspectFacilityDependencies(request *privatev1.InspectFacilityDependenciesRequest) *privatev1.InspectFacilityDependenciesResult
	// SaveAuthoring saves one complete authored session through the save
	// behind App.SaveAuthoring, with Claude as the actor: the same
	// validation, revisions, publication, persistence, and logging as an
	// Overseer save, and a session-state event that attributes the step.
	SaveAuthoring(ctx context.Context, save AuthoringSave) domain.FacilityOperationResult
	// ReplaceTerminalGroups runs App.ReplaceTerminalGroups with the complete
	// group set. It returns ErrCoordinationStale when App refused only
	// because coordinationRevision had moved on, so RetryCoordination can
	// retry. App refuses the replacement when document, the Snapshot.Document
	// it was decided on, is no longer the open document, or when basis no
	// longer holds.
	ReplaceTerminalGroups(ctx context.Context, groups []domain.TerminalGroup, document, sessionRevision, coordinationRevision uint64, basis Basis) (TerminalGroupsReplacement, error)

	// The live-play methods below serve perform_live_action
	// (contracts/agent-tools.md § Live actions). Each runs the App method of
	// the same name with the payload the Overseer sends, so App's locks,
	// preconditions, refusals, and publication stay the only ones (FR-028).

	// StartBroadcast runs App.StartBroadcast.
	StartBroadcast(ctx context.Context) LiveResult
	// EndBroadcast runs App.EndBroadcast.
	EndBroadcast(ctx context.Context) LiveResult
	// RequestTerminalActivation runs App.RequestTerminalActivation with the
	// LiveTerminalPayload the Overseer builds from the canonical terminal
	// terminalID: its ID, name, menu, hacking level, and intro text.
	RequestTerminalActivation(ctx context.Context, terminalID string) LiveResult
	// RequestTerminalClear runs App.RequestTerminalClear.
	RequestTerminalClear(ctx context.Context) LiveResult
	// ResolveTerminalSwitch runs App.ResolveTerminalSwitch.
	ResolveTerminalSwitch(ctx context.Context, switchID string, choice domain.TerminalSwitchChoice) LiveResult
	// ResolveCommandExecution runs App.ResolveCommandExecution.
	ResolveCommandExecution(ctx context.Context, requestID string, decision domain.CommandExecutionDecision) LiveResult
	// ResolveTerminalNavigation runs App.ResolveTerminalNavigation.
	ResolveTerminalNavigation(ctx context.Context, requestID string, decision domain.TerminalNavigationDecision) LiveResult
	// ApplyFacilityDeviceTransition, ForceFacilityDeviceState,
	// SetFacilityConditionActive, and ResetFacilityDevice run the App
	// play-card method of the same name with Claude as the actor, so the
	// device feed names Claude (FR-058).
	ApplyFacilityDeviceTransition(ctx context.Context, play FacilityPlay) domain.FacilityOperationResult
	ForceFacilityDeviceState(ctx context.Context, play FacilityPlay) domain.FacilityOperationResult
	SetFacilityConditionActive(ctx context.Context, play FacilityPlay) domain.FacilityOperationResult
	ResetFacilityDevice(ctx context.Context, play FacilityPlay) domain.FacilityOperationResult
	// ResetScene runs App.ResetScene with Claude as the actor.
	ResetScene(ctx context.Context, reset SceneReset) domain.FacilityOperationResult
	// ResetCommandState runs App.ResetCommandState. App refuses the reset
	// as Stale when expectedDocument, the Snapshot.Document it was decided
	// on, is no longer the open document: a copy of the session has the
	// same command states.
	ResetCommandState(ctx context.Context, terminalID, commandID string, expectedDocument uint64) LiveResult
	// ResetFailedHack runs App.ResetFailedHack with the LiveTerminalPayload
	// the Overseer builds from the canonical terminal terminalID. App refuses
	// the reset as Stale when the puzzle the players see is no longer
	// decided, the one the action was decided on, checked in the same
	// coordinator commit that would replace it.
	ResetFailedHack(ctx context.Context, terminalID string, decided HackTarget) LiveResult
	// ForceHackSuccess runs App.ForceHackSuccess, refused as Stale like
	// ResetFailedHack when the puzzle is no longer decided.
	ForceHackSuccess(ctx context.Context, decided HackTarget) LiveResult
	// SetActiveController runs App.SetActiveController.
	SetActiveController(ctx context.Context, sessionID domain.LogicalSessionID) LiveResult
	// AssignCharacter runs App.AssignCharacter.
	AssignCharacter(ctx context.Context, sessionID domain.LogicalSessionID, characterID domain.CharacterID) LiveResult
	// ReleaseCharacter runs App.ReleaseCharacter.
	ReleaseCharacter(ctx context.Context, sessionID domain.LogicalSessionID) LiveResult
	// MoveCharacter runs App.MoveCharacter.
	MoveCharacter(ctx context.Context, characterID domain.CharacterID, toSessionID domain.LogicalSessionID) LiveResult
	// RenameLogicalSession runs App.RenameLogicalSession, which App refuses
	// when basis no longer holds.
	RenameLogicalSession(ctx context.Context, sessionID domain.LogicalSessionID, fallbackName string, basis Basis) LiveResult

	// The file methods below serve the file tools (contracts/agent-tools.md
	// tools 14–18). A path reaches them only after the path rules of
	// research R10. The session and player-configuration methods take the
	// authoring revision the call was decided on, 0 with no session open, as
	// expectedAuthoringRevision. App refuses the call as Stale when the
	// current revision differs, checked under the lock the Overseer's own
	// file commands hold, so a session the GM opens or changes while the call
	// waits is never replaced or relinked unconfirmed (FR-036).

	// OpenSessionAt runs App.OpenSessionAt, the Overseer's «Открыть сессию»
	// without the dialog, and then loads the session's player configuration
	// as the Overseer does after it opens a session. An invalid file leaves
	// the open session open.
	OpenSessionAt(ctx context.Context, path string, expectedAuthoringRevision uint64) SessionFile
	// ReadSessionAt runs App.ReadSessionAt: it decodes and verifies the
	// session file at path as OpenSessionAt does before it opens one, and
	// opens nothing. OK reports that the file would open; otherwise Error is
	// the reason OpenSessionAt would give. It never changes state.
	ReadSessionAt(path string) SessionFile
	// CreateSessionAt runs App.CreateSessionAt, «Новая сессия» without the
	// dialog. An empty name names the session after its file.
	CreateSessionAt(ctx context.Context, path, name string, expectedAuthoringRevision uint64) SessionFile
	// OpenPlayerConfigAt runs App.OpenPlayerConfigAt: it loads the player
	// configuration at path and links it to the open session.
	OpenPlayerConfigAt(ctx context.Context, path string, expectedAuthoringRevision uint64) PlayerConfigFile
	// CreatePlayerConfigAt runs App.CreatePlayerConfigAt: an empty player
	// configuration at path, linked to the open session. An empty name names
	// it after its file.
	CreatePlayerConfigAt(ctx context.Context, path, name string, expectedAuthoringRevision uint64) PlayerConfigFile
	// SavedSession waits, until ctx ends, for the open session's pending
	// saves to reach its file (session.Service.WaitSaved), and returns the
	// open session with the bytes its file holds then. It writes nothing.
	SavedSession(ctx context.Context) (SavedSession, error)
	// WriteRunCard replaces the file at path with data atomically, as the
	// session's own saves do (session.Storage.WriteAtomic), unless ctx has
	// ended. Only write_handout_pack calls it, for the run card.
	WriteRunCard(ctx context.Context, path string, data []byte) error

	// The character methods below serve change_character
	// (contracts/agent-tools.md #20). Each runs the App method of the same
	// name with the payload the Overseer's character editor sends and
	// coordinationRevision as its expected revision, so App's validation,
	// rules for assigned characters, persistence to the player
	// configuration, and publication stay the only ones (FR-054). Each
	// returns ErrCoordinationStale when App refused only because
	// coordinationRevision had moved on, so RetryCoordination can retry.

	// AddCharacter runs App.AddCharacter. App gives the new character its
	// stable ID (FR-055).
	AddCharacter(ctx context.Context, profile CharacterProfile, coordinationRevision uint64) (CharacterChange, error)
	// UpdateCharacter runs App.UpdateCharacter: profile replaces the whole
	// profile of characterID, which keeps its ID.
	UpdateCharacter(ctx context.Context, characterID domain.CharacterID, profile CharacterProfile, coordinationRevision uint64) (CharacterChange, error)
	// DeleteCharacter runs App.DeleteCharacter.
	DeleteCharacter(ctx context.Context, characterID domain.CharacterID, coordinationRevision uint64) (CharacterChange, error)
}

// CharacterProfile is a character's complete profile, as the Overseer's
// character editor sends it.
type CharacterProfile struct {
	Name                string
	Intelligence        int
	HackerPerkAvailable bool
}

// CharacterChange is App's answer to a character change, as the Overseer
// receives it.
type CharacterChange struct {
	// OK is true when App accepted the change.
	OK bool
	// Error is App's reason for a refusal.
	Error string
	// Roster is the roster after the call, in the Overseer's order.
	Roster []domain.MasterRosterEntry
}

// SessionFile is App's answer to opening or creating a session by path, as
// the Overseer receives it.
type SessionFile struct {
	// OK is true when App opened the session.
	OK bool
	// Error is App's reason for a refusal.
	Error string
	// BroadcastRunning is true when App refused because a broadcast runs.
	BroadcastRunning bool
	// Stale is true when App refused because the authoring revision had
	// moved on from the expected one.
	Stale bool
	// Path and Session are the opened session.
	Path    string
	Session *domain.Session
}

// PlayerConfigFile is App's answer to opening or creating a player
// configuration by path, as the Overseer receives it.
type PlayerConfigFile struct {
	// OK is true when App loaded the configuration and linked it.
	OK bool
	// Error is App's reason for a refusal.
	Error string
	// BroadcastRunning is true when App refused because a broadcast runs.
	BroadcastRunning bool
	// Stale is true when App refused because the authoring revision had
	// moved on from the expected one.
	Stale bool
	// Path is the configuration's file.
	Path string
	// Reference is the open session's link to it, relative to the session's
	// folder.
	Reference string
	// Roster is the installed roster.
	Roster []domain.MasterRosterEntry
}

// SavedSession is the open session as Overseer.SavedSession found it once
// its pending saves were written.
type SavedSession struct {
	// Path is the session's file.
	Path string
	// Session is the canonical session.
	Session domain.Session
	// Document and AuthoringRevision are the open document and the
	// session's authoring revision, as Snapshot reports them.
	Document          uint64
	AuthoringRevision uint64
	// File is what the file at Path holds.
	File []byte
}

// LiveResult is App's answer to a live-play command, as the Overseer
// receives it.
type LiveResult struct {
	// OK is true when App accepted the command.
	OK bool
	// Error is App's reason for a refusal.
	Error string
	// SwitchID is set when App needs a decision about the unfinished
	// progress of the current terminal before it changes the active
	// terminal (status "decision-required"). ResolveTerminalSwitch answers
	// it.
	SwitchID string
	// Facility is the facility operation of an approved player command that
	// had one.
	Facility *domain.FacilityOperationResult
	// Stale is true when App refused because the command was decided on a
	// document that is no longer open, or on a hacking puzzle the players no
	// longer see.
	Stale bool
}

// FacilityPlay is the payload of one play-card change: App's
// FacilityDeviceTransitionPayload, FacilityDeviceForcePayload,
// FacilityConditionActivePayload, or FacilityDeviceResetPayload. Each method
// reads the fields its payload has.
type FacilityPlay struct {
	DeviceID                 string
	TransitionID             string
	StateID                  string
	ConditionID              string
	Active                   bool
	ExpectedFacilityRevision uint64
	CorrelationID            string
	// ExpectedDocument is the Snapshot.Document the change was decided on.
	// App refuses the change as stale when another document is open by the
	// time it runs: a copy of the session has the same facility revision.
	ExpectedDocument uint64
	// Basis is what a change that applies without asking was decided on.
	// App refuses the change when it no longer holds; see Basis.
	Basis Basis
}

// SceneReset is App's SceneResetPayload with the document it was decided
// on.
type SceneReset struct {
	ExpectedSessionRevision  uint64
	ExpectedFacilityRevision uint64
	CorrelationID            string
	// ExpectedDocument is as in FacilityPlay.
	ExpectedDocument uint64
}

// AuthoringSave is one apply_authoring_changes step as the App saves it.
type AuthoringSave struct {
	// Session is the complete candidate: the canonical session with the
	// step's changes applied.
	Session domain.Session
	// ExpectedAuthoringRevision is the authoring revision the step is based
	// on; App refuses the save as stale when it moved on.
	ExpectedAuthoringRevision uint64
	// CorrelationID ties the App's records of the save to the call.
	CorrelationID string
	// Label is the step's label. The Overseer's undo history shows it as
	// "CLAUDE: " + Label.
	Label string
	// Basis is what a step that saves without asking was decided on. App
	// refuses the save when it no longer holds; see Basis.
	Basis Basis
}

// TerminalGroupsReplacement is the outcome of App.ReplaceTerminalGroups.
type TerminalGroupsReplacement struct {
	// OK is true when App accepted the groups.
	OK bool
	// Error is App's reason for a refusal, as the Overseer receives it.
	Error string
	// SessionRevision and Session are the canonical session after the call;
	// Session is nil when App returned none.
	SessionRevision uint64
	Session         *domain.Session
}

// Status is the part of get_status that the runtime Snapshot does not hold.
// It is limited to what FR-013 allows: no access key, provider token, player
// password, or other secure-store content, and public access only as its
// redacted state and the player addresses.
type Status struct {
	// SessionPath is the absolute path of the open session, or "".
	SessionPath string
	// PublicAccess is the redacted public-access state.
	PublicAccess PublicAccessState
	// PlayerAddresses are the addresses players open: the LAN address and,
	// while public access is on, the public link.
	PlayerAddresses []string
}

// PublicAccessState is the redacted public-access state that get_status
// reports.
type PublicAccessState string

// The public-access states.
const (
	PublicAccessOff      PublicAccessState = "off"
	PublicAccessStarting PublicAccessState = "starting"
	PublicAccessOn       PublicAccessState = "on"
	PublicAccessStopping PublicAccessState = "stopping"
	PublicAccessFailed   PublicAccessState = "error"
)

// SessionCheck is the report of one session check, shared with the
// Overseer's «ПРОВЕРИТЬ СЕССИЮ».
type SessionCheck struct {
	// OK is false when no session is open. The other fields are then empty.
	OK bool
	// SessionRevision and AuthoringRevision identify the checked session.
	SessionRevision   uint64
	AuthoringRevision uint64
	// Problems and Notes are in report order.
	Problems []domain.SessionFinding
	Notes    []domain.SessionFinding
}

// Snapshot is the runtime state at one instant: the canonical session and the
// Overseer's coordination projection. The root composition builds one for
// every Overseer.Snapshot call and for every accepted publication it passes
// to Service.OnState. Dependency guards evaluate snapshots, and results
// report their revisions.
//
// A Snapshot is immutable: the values its pointers reach must never change.
type Snapshot struct {
	// Session is the canonical session, or nil when none is open.
	Session *domain.Session
	// Document identifies the opening of the open document: it changes
	// whenever a document becomes active, even the same file again, and
	// never on an edit, a save, or play. Two copies of one session share
	// their facility revision, and their session revisions restart alike,
	// so the guards that compare those revisions compare it too. It is 0
	// when no session is open.
	Document uint64
	// SessionRevision is the saved revision of Session.
	SessionRevision uint64
	// AuthoringRevision counts accepted changes to the authored configuration
	// of Session. Live values never advance it.
	AuthoringRevision uint64
	// Coordination is the Overseer's coordination projection, or nil before
	// the coordinator starts.
	Coordination *domain.MasterCoordinationState
	// PuzzleID identifies the hacking puzzle of the active terminal. It is
	// empty when no puzzle runs. It stays the same when the puzzle is solved
	// or locked out; PuzzleStage tells those apart.
	PuzzleID string
	// PuzzleStage is how far that puzzle got.
	PuzzleStage PuzzleStage
	// ReturnRoute lists the terminals the players' «НАЗАД» returns through,
	// in the coordinator's stack order: «НАЗАД» returns to the last one
	// first. It is empty when «НАЗАД» returns nowhere. Showing or clearing a
	// terminal drops it.
	ReturnRoute []string
	// RuntimeTerminals lists the terminals the running broadcast keeps a
	// runtime for: the active one and every one whose progress a switch
	// preserved. App refuses a step that removes one of them.
	RuntimeTerminals []string
}

// HackTarget is the hacking puzzle the players see: the active terminal, its
// puzzle, and the puzzle's stage, which a HACK guard watches.
type HackTarget struct {
	TerminalID string
	PuzzleID   string
	Stage      PuzzleStage
}

// PuzzleStage is how far the active terminal's hacking puzzle got.
type PuzzleStage int

// The puzzle stages. The zero stage is a puzzle in progress, or no puzzle.
const (
	PuzzleInProgress PuzzleStage = iota
	PuzzleSolved
	PuzzleLockedOut
)

// FacilityRevision returns the revision of the session's facility state.
func (s Snapshot) FacilityRevision() uint64 {
	if s.Session == nil || s.Session.Facility == nil {
		return 0
	}
	return s.Session.Facility.Revision
}

// CoordinationRevision returns the revision of the coordination projection.
// It advances on every player navigation and hacking move.
func (s Snapshot) CoordinationRevision() uint64 {
	if s.Coordination == nil {
		return 0
	}
	return s.Coordination.Revision
}

// BroadcastID returns the ID of the running broadcast, or "" when none runs.
func (s Snapshot) BroadcastID() domain.BroadcastID {
	if s.Coordination == nil || s.Coordination.Broadcast == nil {
		return ""
	}
	return s.Coordination.Broadcast.ID
}

// Broadcasting reports whether a broadcast is running. Confirmation rules A,
// B, and C apply only then.
func (s Snapshot) Broadcasting() bool {
	return s.BroadcastID() != ""
}

// Hack returns the hacking puzzle the players see.
func (s Snapshot) Hack() HackTarget {
	return HackTarget{TerminalID: s.ActiveTerminalID(), PuzzleID: s.PuzzleID, Stage: s.PuzzleStage}
}

// ActiveTerminalID returns the terminal the players see, or "".
func (s Snapshot) ActiveTerminalID() string {
	if s.Coordination == nil || s.Coordination.Broadcast == nil || s.Coordination.Broadcast.ActiveTerminalID == nil {
		return ""
	}
	return *s.Coordination.Broadcast.ActiveTerminalID
}

// ControllerSessionID returns the logical session that controls the active
// terminal, or "".
func (s Snapshot) ControllerSessionID() domain.LogicalSessionID {
	if s.Coordination == nil || s.Coordination.Broadcast == nil || s.Coordination.Broadcast.ControllerSessionID == nil {
		return ""
	}
	return *s.Coordination.Broadcast.ControllerSessionID
}

// PlayerConfigPath returns the file of the loaded player configuration, or
// "" when none is loaded.
func (s Snapshot) PlayerConfigPath() string {
	if s.Coordination == nil || s.Coordination.PlayerConfig == nil {
		return ""
	}
	return s.Coordination.PlayerConfig.FilePath
}

// rosterDigestEntry is the canonical JSON form of one roster entry in the
// roster digest.
type rosterDigestEntry struct {
	ID           domain.CharacterID `json:"id"`
	Name         string             `json:"name"`
	Intelligence int                `json:"int"`
	HackerPerk   bool               `json:"perk"`
}

// RosterDigest returns the hex SHA-256 of the roster's entries, sorted by ID,
// as the JSON array [{"id","name","int","perk"}]. Claims do not affect it, so
// assigning a character leaves a ROSTER guard valid.
func (s Snapshot) RosterDigest() string {
	return rosterDigest(s.rosterEntries())
}

// rosterEntries returns the roster as the digest sees it: sorted by ID and
// without claims.
func (s Snapshot) rosterEntries() []rosterDigestEntry {
	entries := []rosterDigestEntry{}
	if s.Coordination != nil {
		for _, entry := range s.Coordination.Roster {
			entries = append(entries, rosterDigestEntry{
				ID: entry.ID, Name: entry.Name, Intelligence: entry.Intelligence, HackerPerk: entry.HackerPerkAvailable,
			})
		}
	}
	slices.SortFunc(entries, func(a, b rosterDigestEntry) int { return cmp.Compare(a.ID, b.ID) })
	return entries
}

func rosterDigest(entries []rosterDigestEntry) string {
	// Marshal cannot fail: every field is a string, an int, or a bool.
	encoded, _ := json.Marshal(entries)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// Revisions returns the snapshot's revisions as tool results report them.
func (s Snapshot) Revisions() *agentv1.Revisions {
	return &agentv1.Revisions{
		SessionRevision:      s.SessionRevision,
		AuthoringRevision:    s.AuthoringRevision,
		FacilityRevision:     s.FacilityRevision(),
		CoordinationRevision: s.CoordinationRevision(),
		BroadcastId:          string(s.BroadcastID()),
		RosterDigest:         s.RosterDigest(),
		Document:             s.Document,
	}
}

// Clock is the agent's time source. Confirmation expiry, poll gaps, event-wait
// limits, task retention, and read aggregation all use it, so tests drive
// them with a fake and never wait on real time.
type Clock interface {
	// Now returns the current time.
	Now() time.Time
	// AfterFunc calls f once d has elapsed. stop prevents a call that has not
	// started yet and reports whether it did.
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

// SystemClock returns the Clock backed by the time package.
func SystemClock() Clock {
	return systemClock{}
}

type systemClock struct{}

func (systemClock) Now() time.Time {
	return time.Now()
}

func (systemClock) AfterFunc(d time.Duration, f func()) func() bool {
	return time.AfterFunc(d, f).Stop
}

// Random is the source of task, confirmation, and correlation IDs.
// crypto/rand.Reader satisfies it; tests use a deterministic reader.
type Random interface {
	Read(p []byte) (n int, err error)
}

var idEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// newID returns prefix followed by 26 lowercase base32 characters that encode
// 128 random bits.
func newID(random Random, prefix string) (string, error) {
	var raw [16]byte
	if _, err := io.ReadFull(random, raw[:]); err != nil {
		return "", fmt.Errorf("read random ID: %w", err)
	}
	return prefix + strings.ToLower(idEncoding.EncodeToString(raw[:])), nil
}
