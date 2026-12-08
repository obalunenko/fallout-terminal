package agent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

const (
	// historyLimit caps the entries one broadcast keeps (data-model.md
	// PlayerActionHistory). Older entries drop first.
	historyLimit = 10_000
	// defaultPageSize is the list_player_actions page size when the request
	// names none.
	defaultPageSize = 50
)

// ActivityEvent is one record of the coordinator's semantic audit trail, the
// feed of the player-action history (research R9). The root composition
// converts each audit event the App records into one ActivityEvent, so this
// package never sees control types. It holds log-safe identifiers and
// categories only, never display names or authored text.
type ActivityEvent struct {
	// Name is the audit event name, for example "player.connected" or
	// "command.decision".
	Name string
	// Mode is the event's mode, for example "navigation-entry" or
	// "terminal-transition".
	Mode string
	// Outcome, Decision, and Reason are the event's safe categories.
	Outcome  string
	Decision string
	Reason   string
	// Revision is the coordination revision of the commit that emitted the
	// event.
	Revision uint64
	// BroadcastID is the broadcast the event belongs to, or "" outside one.
	BroadcastID domain.BroadcastID
	// SessionID is the player's logical session.
	SessionID domain.LogicalSessionID
	// CharacterID is the character the session held when the event was
	// committed, or "" when it held none. Later releases, moves, and
	// reassignments never change who an entry names (FR-030a).
	CharacterID domain.CharacterID
	// TerminalID and NodeID name the terminal and the command or entry the
	// event concerns.
	TerminalID string
	NodeID     string
	// RequestID is the player request the event belongs to.
	RequestID string
	// PuzzleID identifies a hacking puzzle; it is never its answer.
	PuzzleID string
}

// OnActivity records one player-activity event in the history of the
// running broadcast and ends the event waits it matches. Root composition
// calls it for every audit event in commit order, from inside the
// coordinator's commit, so it never blocks and never calls the Overseer.
func (s *Service) OnActivity(event ActivityEvent) {
	s.actions.append(s.clock.Now(), event)
}

// historyEntry is one PlayerActionHistory entry. It keeps safe identifiers
// only, including the character who acted: display names are resolved from
// the current snapshot when Claude reads the entry.
type historyEntry struct {
	sequence         uint64
	occurredAt       time.Time
	kind             agentv1.PlayerActionKind
	logicalSessionID domain.LogicalSessionID
	characterID      domain.CharacterID
	terminalID       string
	nodeID           string
	requestID        string
	outcome          string
	reason           string
	puzzleID         string
}

// actionHistory is the player-action history of the running broadcast
// (data-model.md PlayerActionHistory) and the registry of the event waits
// that watch it and the published state.
//
// Activity arrives in commit order from inside the coordinator's commit;
// states arrive later, from the root's delivery goroutine or a tool call. So
// its lock is never held while anything outside it runs, and an event
// matches a wait by closing a channel.
type actionHistory struct {
	mu sync.Mutex
	// broadcastID is the broadcast the entries belong to, or "".
	broadcastID domain.BroadcastID
	// ended is the broadcast that ended last; its late events are dropped.
	ended domain.BroadcastID
	// endNotice is all the history keeps of ended until a wait reports its
	// end, and nil after; see endBroadcastLocked.
	endNotice *endNotice
	// entries hold the broadcast's latest entries, oldest first.
	entries entryRing
	// nextSequence is the sequence of the next entry; it starts at 1.
	nextSequence uint64
	// truncatedBefore is the oldest sequence still held once an entry has
	// dropped, and 0 before.
	truncatedBefore uint64
	// reported is the newest sequence of the broadcast that a result handed
	// to Claude: the end of a page or of a wait's actions, or the cursor a
	// wait counts after. The end notice counts the actions after it as
	// undelivered.
	reported uint64
	// lastRevision is the highest coordination revision of the recorded
	// events. A state of an older revision was built before them, so it
	// never starts or ends a broadcast.
	lastRevision uint64
	// faultBlocked is the request of the newest fault-blocked entry. The
	// coordinator emits its command.request_outcome in the same commit, and
	// an entry observed from a published state can arrive between them.
	faultBlocked string
	// state is the newest state observed.
	state   Snapshot
	waiters map[*waiter]struct{}
	// clock times the entries observed from published states; nil reads
	// the system clock.
	clock Clock
}

// endNotice is the one-time, content-free notice of the end of a broadcast
// that Claude has not yet been told about in full (FR-030a): two sequences,
// from which a wait naming the broadcast counts the actions no result
// delivered. It holds no action.
type endNotice struct {
	// last is the sequence of the broadcast's newest action.
	last uint64
	// reported is the newest sequence a result had handed to Claude when the
	// broadcast ended.
	reported uint64
}

// undelivered counts the actions after both the newest sequence handed to
// Claude and after, the cursor of the wait that reports the end.
func (n endNotice) undelivered(after uint64) uint64 {
	if seen := max(n.reported, after); seen < n.last {
		return n.last - seen
	}
	return 0
}

// entryRing keeps at most historyLimit entries in sequence order.
type entryRing struct {
	buf  []historyEntry
	head int
}

// push appends entry and reports whether the oldest entry dropped.
func (r *entryRing) push(entry historyEntry) bool {
	if len(r.buf) < historyLimit {
		r.buf = append(r.buf, entry)
		return false
	}
	r.buf[r.head] = entry
	r.head = (r.head + 1) % len(r.buf)
	return true
}

func (r *entryRing) len() int {
	return len(r.buf)
}

// at returns the index-th oldest entry.
func (r *entryRing) at(index int) historyEntry {
	return r.buf[(r.head+index)%len(r.buf)]
}

// after returns copies of at most limit entries with a sequence above
// sequence, oldest first, and whether more follow.
func (r *entryRing) after(sequence uint64, limit int) ([]historyEntry, bool) {
	start := r.indexAfter(sequence)
	end := min(r.len(), start+limit)
	entries := make([]historyEntry, 0, end-start)
	for index := start; index < end; index++ {
		entries = append(entries, r.at(index))
	}
	return entries, end < r.len()
}

// latest returns copies of the newest limit entries, oldest first.
func (r *entryRing) latest(limit int) []historyEntry {
	start := max(0, r.len()-limit)
	entries := make([]historyEntry, 0, r.len()-start)
	for index := start; index < r.len(); index++ {
		entries = append(entries, r.at(index))
	}
	return entries
}

// indexAfter is the index of the first entry with a sequence above
// sequence. Sequences are contiguous, so it is computed, not searched.
func (r *entryRing) indexAfter(sequence uint64) int {
	if r.len() == 0 {
		return 0
	}
	first := r.at(0).sequence
	if sequence < first {
		return 0
	}
	return min(r.len(), int(sequence-first)+1)
}

// outcomeFaultBlocked is the outcome, and the reason of its history entry,
// of a player action a fault's capability block refused.
const outcomeFaultBlocked = "fault-blocked"

// actionKind maps an audit event to the PlayerActionKind it records, per the
// audit-event table of data-model.md. The second result is false for events
// that are not player actions: Overseer and Claude facility actions, which
// reach waits through the published state, and non-semantic telemetry.
func actionKind(event ActivityEvent) (agentv1.PlayerActionKind, bool) {
	transition := event.Mode == string(domain.CommandBehaviorTerminalTransition)
	switch event.Name {
	case "player.connected":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_CONNECTED, true
	case "player.disconnected":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_DISCONNECTED, true
	case "player.role_changed":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ROLE_CHANGED, true
	case "player.action.outcome":
		// The outcome, not the request, carries what happened. A fault's
		// capability block refuses an entry or a command before anything
		// else sees it, so it is the facility's refusal. A blocked hack
		// guess is already its hack.guess or hack.pattern event's entry.
		if event.Outcome == outcomeFaultBlocked && (event.Mode == "navigation-entry" || event.Mode == "navigation-command") {
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED, true
		}
		switch event.Mode {
		case "navigation-enter", "navigation-back":
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_NAVIGATED, true
		case "navigation-entry":
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_ENTRY_OPENED, true
		case "select-character":
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER, true
		}
	case "command.request_received", "command.request_outcome":
		if transition {
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED, true
		}
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED, true
	case "command.decision":
		if transition {
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_DECIDED, true
		}
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_DECIDED, true
	case "hack.started":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_STARTED, true
	case "hack.guess", "hack.pattern":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_GUESS, true
	case "hack.succeeded":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_SOLVED, true
	case "hack.failed":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_HACK_LOCKED_OUT, true
	case "hack.interrupted", "hack.reset":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_OTHER, true
	case "facility.request_received":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REQUEST, true
	case "facility.failure":
		return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED, true
	case "facility.decision":
		if event.Outcome == "declined" {
			return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED, true
		}
	}
	return agentv1.PlayerActionKind_PLAYER_ACTION_KIND_UNSPECIFIED, false
}

// append records event at now when it is a player action of a broadcast.
// An event of a broadcast other than the current one starts that broadcast's
// history: its state has not been observed yet.
func (h *actionHistory) append(now time.Time, event ActivityEvent) {
	kind, ok := actionKind(event)
	if !ok || event.BroadcastID == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if event.BroadcastID == h.ended && event.BroadcastID != h.broadcastID {
		return
	}
	h.lastRevision = max(h.lastRevision, event.Revision)
	if event.BroadcastID != h.broadcastID {
		h.switchBroadcastLocked(event.BroadcastID)
	}
	if event.Name == "command.request_outcome" && event.RequestID != "" && event.RequestID == h.faultBlocked {
		// The coordinator's «invalid» outcome of the same refusal; its
		// fault-blocked entry already says why.
		h.faultBlocked = ""
		return
	}
	entry := historyEntry{
		occurredAt: now, kind: kind,
		logicalSessionID: event.SessionID, characterID: event.CharacterID, terminalID: event.TerminalID, nodeID: event.NodeID,
		requestID: event.RequestID, outcome: event.Outcome, reason: event.Reason, puzzleID: event.PuzzleID,
	}
	if kind == agentv1.PlayerActionKind_PLAYER_ACTION_KIND_FACILITY_REFUSED && event.Outcome == outcomeFaultBlocked {
		entry.reason = outcomeFaultBlocked
		if event.Mode == "navigation-command" {
			// Only a command gets the coordinator's «invalid» outcome too.
			h.faultBlocked = event.RequestID
		}
	}
	h.pushLocked(entry)
}

// pushLocked numbers entry, keeps it, and ends the waits it matches.
func (h *actionHistory) pushLocked(entry historyEntry) {
	entry.sequence = h.nextSequence
	h.nextSequence++
	if h.entries.push(entry) {
		h.truncatedBefore = h.entries.at(0).sequence
	}
	for w := range h.waiters {
		if w.matchesEntry(entry) {
			h.fireLocked(w, w.entryKind(entry))
		}
	}
}

// The outcomes of a «НАЗАД» return request, as the coordinator names the
// outcomes of a forward transition's decision.
const (
	returnApproved   = "succeeded"
	returnRejected   = "declined"
	returnFailed     = "failed"
	returnSuperseded = "superseded"
)

// recordReturnsLocked records a «НАЗАД» return request that previous did
// not hold and current does, and the end of one that previous held. The
// coordinator audits only forward transitions, so the published state is
// the only trace of a return: its request ID is the one the GM decides and
// a wait's catch-up looks for (FR-031), and its end is told apart by where
// it leaves the players.
func (h *actionHistory) recordReturnsLocked(previous, current Snapshot) {
	before, after := h.pendingReturn(previous), h.pendingReturn(current)
	if before != nil && (after == nil || after.RequestID != before.RequestID) {
		outcome, reason := returnEndOutcome(previous, current, before)
		h.pushLocked(h.returnEntry(previous, before, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_DECIDED, outcome, reason))
	}
	if after != nil && (before == nil || before.RequestID != after.RequestID) {
		h.pushLocked(h.returnEntry(current, after, agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED, "accepted", ""))
	}
}

// returnEndOutcome tells how the «НАЗАД» return request ended that previous
// held and current no longer does, by where current leaves the players:
// the outcome of its agent.player_action record and, for a failure, the
// notice's reason.
func returnEndOutcome(previous, current Snapshot, ended *domain.MasterPendingTerminalNavigation) (outcome, reason string) {
	outcome = returnSuperseded
	switch current.ActiveTerminalID() {
	case ended.TargetTerminalID:
		// An approved return takes the route's last point off; the GM
		// showing the target by hand drops the whole route. A route of
		// one point ends empty either way, so that case reads as
		// approved (research R9).
		if route := previous.ReturnRoute; len(route) > 0 && slices.Equal(route[:len(route)-1], current.ReturnRoute) &&
			previous.FacilityRevision() == current.FacilityRevision() {
			outcome = returnApproved
		}
	case ended.SourceTerminalID:
		// The coordinator clears the notice when the GM rejects the
		// return and sets one, even one like the last, when it fails.
		// A facility replacement or the GM showing the source again
		// also leaves players there without a notice, but changes the
		// facility or drops the «НАЗАД» route; such an end, like any
		// other that is not clear, is superseded, never a rejection
		// the GM did not make.
		notice := current.Coordination.TerminalNavigationNotice
		switch {
		case notice != nil && notice.SourceTerminalID == ended.SourceTerminalID:
			outcome, reason = returnFailed, string(notice.Reason)
		case notice == nil && slices.Equal(previous.ReturnRoute, current.ReturnRoute) &&
			previous.FacilityRevision() == current.FacilityRevision():
			outcome = returnRejected
		}
	}
	return outcome, reason
}

// pendingReturn is the «НАЗАД» return request of snapshot that waits for
// the GM in the history's broadcast, or nil.
func (h *actionHistory) pendingReturn(snapshot Snapshot) *domain.MasterPendingTerminalNavigation {
	if snapshot.Coordination == nil {
		return nil
	}
	pending := snapshot.Coordination.PendingTerminalNavigation
	if pending == nil || pending.Direction != domain.TerminalNavigationReturn ||
		h.broadcastID == "" || pending.BroadcastID != h.broadcastID {
		return nil
	}
	return pending
}

// returnEntry is the history entry of the return request pending as
// snapshot holds it: the controller, who alone asks for a return, at the
// terminal it leaves.
func (h *actionHistory) returnEntry(
	snapshot Snapshot, pending *domain.MasterPendingTerminalNavigation, kind agentv1.PlayerActionKind, outcome, reason string,
) historyEntry {
	now := time.Now()
	if h.clock != nil {
		now = h.clock.Now()
	}
	entry := historyEntry{
		occurredAt: now, kind: kind, logicalSessionID: snapshot.ControllerSessionID(),
		terminalID: pending.SourceTerminalID, requestID: pending.RequestID, outcome: outcome, reason: reason,
	}
	if session := logicalSessionByID(snapshot, entry.logicalSessionID); session != nil && session.Character != nil {
		entry.characterID = session.Character.ID
	}
	return entry
}

// observe takes a published state: a broadcast that ended releases every
// wait and clears the history, a new broadcast starts an empty one, and the
// state ends the waits whose kind it shows. A state older than the recorded
// events never changes the broadcast.
func (h *actionHistory) observe(snapshot Snapshot) {
	h.mu.Lock()
	defer h.mu.Unlock()
	revision := snapshot.CoordinationRevision()
	previous := h.state
	if revision >= previous.CoordinationRevision() {
		h.state = snapshot
	}
	if id := snapshot.BroadcastID(); id != h.broadcastID && revision >= h.lastRevision {
		h.switchBroadcastLocked(id)
	}
	if revision > previous.CoordinationRevision() {
		h.recordReturnsLocked(previous, snapshot)
	}
	for w := range h.waiters {
		if kind, ok := w.stateEvent(snapshot); ok {
			h.fireLocked(w, kind)
		}
	}
}

// switchBroadcastLocked ends the current broadcast, if any, and starts the
// empty history of id, which is "" when no broadcast runs.
func (h *actionHistory) switchBroadcastLocked(id domain.BroadcastID) {
	if h.broadcastID != "" {
		h.endBroadcastLocked()
	}
	h.broadcastID = id
	h.faultBlocked = ""
	h.entries = entryRing{}
	h.nextSequence = 1
	h.truncatedBefore = 0
	h.reported = 0
}

// endBroadcastLocked releases every wait with BROADCAST_ENDED and the
// broadcast's actions after its own cursor, in one page as for any event,
// before switchBroadcastLocked clears the history (FR-030a, FR-031).
// Nothing of the broadcast stays but the end notice, and only while Claude
// has not been told about the end in full: when no wait ran, or a wait's
// page left more actions. The next wait naming the broadcast reports the
// end from it once, with the number of actions no result delivered. The end
// of the next broadcast replaces it.
func (h *actionHistory) endBroadcastLocked() {
	notify := len(h.waiters) == 0
	for w := range h.waiters {
		h.fireLocked(w, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED)
		notify = notify || w.more
	}
	h.ended = h.broadcastID
	h.endNotice = nil
	if notify {
		h.endNotice = &endNotice{last: h.lastSequenceLocked(), reported: h.reported}
	}
}

// noticesEndLocked reports whether a wait whose cursor was read in readIn
// reports the end of that broadcast from its notice.
func (h *actionHistory) noticesEndLocked(readIn domain.BroadcastID) bool {
	return h.endNotice != nil && readIn != "" && readIn == h.ended && readIn != h.broadcastID
}

// lastSequenceLocked is the sequence of the newest entry, or 0.
func (h *actionHistory) lastSequenceLocked() uint64 {
	if h.nextSequence == 0 {
		return 0
	}
	return h.nextSequence - 1
}

// historyPage is one page of entries with the state of the history.
type historyPage struct {
	broadcastID     domain.BroadcastID
	entries         []historyEntry
	more            bool
	lastSequence    uint64
	truncatedBefore uint64
	// after is the sequence the page continues after.
	after uint64
	// ended is the broadcast the cursor was read in when it has ended, or
	// "".
	ended domain.BroadcastID
}

// checkCursor refuses a sequence above 0 given without broadcastID, the
// broadcast it was read in. Sequences restart at 1 in each broadcast, so the
// server cannot tell which broadcast such a sequence belongs to: counted in
// the running broadcast, a sequence of an ended one would hide the running
// one's first actions, and ignored, it would return the same page again.
// Every result that hands out a sequence names its broadcast.
func checkCursor(after uint64, broadcastID string) error {
	if after == 0 || broadcastID != "" {
		return nil
	}
	return Errorf(agentv1.AgentErrorCode_AGENT_ERROR_CODE_INVALID_ARGUMENT,
		"Укажите broadcast_id — трансляцию, в которой прочитан after_sequence %d: номера действий в каждой трансляции начинаются с 1.",
		after)
}

// page returns at most size entries of the running broadcast for
// list_player_actions that continue after sequence after, read in broadcast
// readIn. A cursor read in a broadcast that is not running belongs to one
// that has ended and whose history cleared with it, so the page holds none
// of its entries, names it as ended, and starts at the running broadcast's
// first entry.
func (h *actionHistory) page(after uint64, readIn domain.BroadcastID, size int) historyPage {
	h.mu.Lock()
	defer h.mu.Unlock()
	page := historyPage{
		broadcastID: h.broadcastID, lastSequence: h.lastSequenceLocked(), truncatedBefore: h.truncatedBefore,
	}
	if readIn != "" && readIn != h.broadcastID {
		page.ended = readIn
		return page
	}
	page.after = after
	page.entries, page.more = h.entries.after(after, size)
	if n := len(page.entries); n > 0 {
		h.reported = max(h.reported, page.entries[n-1].sequence)
	}
	return page
}

// continueAfterLocked returns the sequence of the current broadcast after
// which a reader continues who last read sequence after in broadcast
// readIn. Sequences restart at 1 in each broadcast, so a sequence read in
// another broadcast, or while none runs, continues from the first entry and
// never hides one.
func (h *actionHistory) continueAfterLocked(after uint64, readIn domain.BroadcastID) uint64 {
	if h.broadcastID == "" || readIn != h.broadcastID {
		return 0
	}
	return after
}

// recent returns the newest limit entries of broadcast id. A history of
// another broadcast is reported empty.
func (h *actionHistory) recent(id domain.BroadcastID, limit int) historyPage {
	h.mu.Lock()
	defer h.mu.Unlock()
	if id == "" || id != h.broadcastID {
		return historyPage{broadcastID: id}
	}
	return historyPage{
		broadcastID: id, entries: h.entries.latest(limit),
		lastSequence: h.lastSequenceLocked(), truncatedBefore: h.truncatedBefore,
	}
}

// cursor returns the broadcast and the sequence after which a wait counts
// its entries: after, read in broadcast readIn, in the broadcast that ended
// last while the history holds its end notice, and otherwise continued in
// the current broadcast; or, when after is nil, the current broadcast's
// newest sequence, so that only new entries count. A cursor in the current
// broadcast is what Claude has read of it.
func (h *actionHistory) cursor(after *uint64, readIn domain.BroadcastID) (domain.BroadcastID, uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if after != nil && h.noticesEndLocked(readIn) {
		return readIn, *after
	}
	sequence := h.lastSequenceLocked()
	if after != nil {
		sequence = h.continueAfterLocked(*after, readIn)
	}
	h.reported = max(h.reported, sequence)
	return h.broadcastID, sequence
}

// waiter is one registered wait_for_game_event (research R9).
type waiter struct {
	// kinds are the awaited kinds; empty means any.
	kinds map[agentv1.GameEventKind]bool
	// cursor is the sequence after which entries count as new.
	cursor uint64
	// broadcastID is the broadcast the cursor belongs to.
	broadcastID domain.BroadcastID
	// last is the newest state compared so far; a state event is a change
	// from it.
	last Snapshot

	// done closes when the wait matched. kind, entries, entriesOf, the
	// broadcast the entries belong to, more, whether more of its entries
	// follow them, and undelivered, the count of an end notice the wait
	// reported, are set before.
	done        chan struct{}
	kind        agentv1.GameEventKind
	entries     []historyEntry
	entriesOf   domain.BroadcastID
	more        bool
	undelivered uint64
}

func newWaiter(kinds []agentv1.GameEventKind, cursor uint64, broadcastID domain.BroadcastID, baseline Snapshot) *waiter {
	w := &waiter{
		kinds: make(map[agentv1.GameEventKind]bool, len(kinds)), cursor: cursor, broadcastID: broadcastID,
		last: baseline, done: make(chan struct{}),
	}
	for _, kind := range kinds {
		w.kinds[kind] = true
	}
	return w
}

// next is the sequence after which the next wait continues once w matched:
// the newest entry it returned, or its cursor.
func (w *waiter) next() uint64 {
	if n := len(w.entries); n > 0 {
		return w.entries[n-1].sequence
	}
	return w.cursor
}

func (w *waiter) wants(kind agentv1.GameEventKind) bool {
	return len(w.kinds) == 0 || w.kinds[kind]
}

func connectionKind(kind agentv1.PlayerActionKind) bool {
	return kind == agentv1.PlayerActionKind_PLAYER_ACTION_KIND_CONNECTED ||
		kind == agentv1.PlayerActionKind_PLAYER_ACTION_KIND_DISCONNECTED
}

// entryKind is the event kind entry reports to w: a connection when w waits
// for one, and otherwise a player action.
func (w *waiter) entryKind(entry historyEntry) agentv1.GameEventKind {
	if connectionKind(entry.kind) && w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_CONNECTION) {
		return agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_CONNECTION
	}
	return agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION
}

// matchesEntry reports whether a new entry ends w: any entry for a
// player-action wait, and a connect or leave for a connection wait.
func (w *waiter) matchesEntry(entry historyEntry) bool {
	if entry.sequence <= w.cursor {
		return false
	}
	return w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_ACTION) ||
		(connectionKind(entry.kind) && w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_PLAYER_CONNECTION))
}

// stateEvent compares snapshot with the newest state w has seen and
// returns the awaited kind it shows (data-model.md § GameEventKind
// matching). A state older than that one was built earlier and is skipped.
// The end of a broadcast is handled by the history, which releases every
// wait.
func (w *waiter) stateEvent(snapshot Snapshot) (agentv1.GameEventKind, bool) {
	if snapshot.CoordinationRevision() < w.last.CoordinationRevision() {
		return agentv1.GameEventKind_GAME_EVENT_KIND_UNSPECIFIED, false
	}
	before := w.last
	w.last = snapshot
	switch {
	case w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED) && newDecision(before, snapshot):
		return agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED, true
	case w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED) &&
		snapshot.Broadcasting() && snapshot.ControllerSessionID() != before.ControllerSessionID():
		return agentv1.GameEventKind_GAME_EVENT_KIND_CONTROLLER_CHANGED, true
	case w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_FACILITY_CHANGED) &&
		snapshot.FacilityRevision() > before.FacilityRevision():
		return agentv1.GameEventKind_GAME_EVENT_KIND_FACILITY_CHANGED, true
	}
	return agentv1.GameEventKind_GAME_EVENT_KIND_UNSPECIFIED, false
}

// newDecision reports whether after holds a player request or a terminal
// switch waiting for the GM that before did not hold.
func newDecision(before, after Snapshot) bool {
	current := after.Coordination
	if current == nil {
		return false
	}
	previous := before.Coordination
	if previous == nil {
		previous = &domain.MasterCoordinationState{}
	}
	if request := current.PendingCommandExecution; request != nil &&
		(previous.PendingCommandExecution == nil || previous.PendingCommandExecution.RequestID != request.RequestID) {
		return true
	}
	if request := current.PendingTerminalNavigation; request != nil &&
		(previous.PendingTerminalNavigation == nil || previous.PendingTerminalNavigation.RequestID != request.RequestID) {
		return true
	}
	if pending := current.PendingSwitch; pending != nil &&
		(previous.PendingSwitch == nil || previous.PendingSwitch.SwitchID != pending.SwitchID) {
		return true
	}
	return false
}

// fireLocked ends w with kind and one page of the entries after its cursor,
// and removes it from the registered waits if it was registered. A wait that
// started with no broadcast running counts the entries of the broadcast that
// started since. The end of the broadcast fires every wait before the
// history clears, so they take their pages as for any other event. A wait
// whose broadcast had already ended when it started takes the end notice
// instead, which no other wait then reports.
func (h *actionHistory) fireLocked(w *waiter, kind agentv1.GameEventKind) {
	w.kind = kind
	w.entriesOf = w.broadcastID
	switch {
	case w.broadcastID == h.broadcastID || w.broadcastID == "":
		w.entries, w.more = h.entries.after(w.cursor, maxPageSize)
		w.entriesOf = h.broadcastID
		h.reported = max(h.reported, w.next())
	case h.noticesEndLocked(w.broadcastID):
		w.undelivered = h.endNotice.undelivered(w.cursor)
		h.endNotice = nil
	}
	delete(h.waiters, w)
	close(w.done)
}

// register adds w, or ends it at once when what it waits for already
// happened: its broadcast ended, matching entries follow its cursor, a
// request after its cursor still waits for the GM, or a newer observed state
// shows an awaited change.
func (h *actionHistory) register(w *waiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.broadcastID != "" && w.broadcastID != h.broadcastID {
		// Its broadcast has ended, and its history with it.
		h.fireLocked(w, agentv1.GameEventKind_GAME_EVENT_KIND_BROADCAST_ENDED)
		return
	}
	// The coordinator's commit waits for this lock, so the replay reads the
	// entries in place instead of copying them.
	for index := h.entries.indexAfter(w.cursor); index < h.entries.len(); index++ {
		entry := h.entries.at(index)
		if w.matchesEntry(entry) {
			h.fireLocked(w, w.entryKind(entry))
			return
		}
		requested := entry.kind == agentv1.PlayerActionKind_PLAYER_ACTION_KIND_COMMAND_REQUESTED ||
			entry.kind == agentv1.PlayerActionKind_PLAYER_ACTION_KIND_TERMINAL_NAVIGATION_REQUESTED
		if requested && entry.requestID != "" && w.wants(agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED) &&
			pendingRequest(w.last, entry.requestID) {
			h.fireLocked(w, agentv1.GameEventKind_GAME_EVENT_KIND_DECISION_NEEDED)
			return
		}
	}
	if kind, ok := w.stateEvent(h.state); ok {
		h.fireLocked(w, kind)
		return
	}
	if h.waiters == nil {
		h.waiters = make(map[*waiter]struct{})
	}
	h.waiters[w] = struct{}{}
}

// unregister removes w if it is still waiting and reports whether it was.
// After false, w has matched: its done channel is closed and its result set.
func (h *actionHistory) unregister(w *waiter) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	_, waiting := h.waiters[w]
	delete(h.waiters, w)
	return waiting
}

// ListPlayerActions is the list_player_actions handler
// (contracts/agent-tools.md #8): the current broadcast's player actions in
// pages, after a sequence number read in broadcast_id, with display names
// resolved from the current state. A sequence above 0 without broadcast_id
// is refused, and a broadcast_id of a broadcast that has ended returns no
// actions and says that it ended. It reads the history the App's audit
// trail feeds, never the log files (FR-030a), and never changes state.
func ListPlayerActions(_ context.Context, call *Call) (Reply, error) {
	request := call.Request.(*agentv1.ListPlayerActionsRequest)
	if err := checkCursor(request.GetAfterSequence(), request.GetBroadcastId()); err != nil {
		return Reply{}, err
	}
	size := int(request.GetPageSize())
	if size == 0 {
		size = defaultPageSize
	}
	call.actions.observe(call.Snapshot)
	page := call.actions.page(request.GetAfterSequence(), domain.BroadcastID(request.GetBroadcastId()), size)
	result := &agentv1.PlayerActionPage{
		BroadcastId:             string(page.broadcastID),
		Actions:                 playerActions(page.entries, call.Snapshot),
		More:                    page.more,
		NextAfterSequence:       page.after,
		TruncatedBeforeSequence: page.truncatedBefore,
	}
	if page.ended != "" {
		result.Message = fmt.Sprintf("трансляция %s закончилась, история её действий очищена", page.ended)
	}
	if n := len(page.entries); n > 0 {
		result.NextAfterSequence = page.entries[n-1].sequence
	}
	return Immediate(result), nil
}

// playerActions resolves entries against snapshot.
func playerActions(entries []historyEntry, snapshot Snapshot) []*agentv1.PlayerAction {
	actions := make([]*agentv1.PlayerAction, 0, len(entries))
	for _, entry := range entries {
		actions = append(actions, playerAction(entry, snapshot))
	}
	return actions
}

// playerAction builds the PlayerAction of entry with the character,
// terminal, and node names of snapshot, so a renamed character reads with
// its current name. The character is the one who acted, whoever holds it
// now.
func playerAction(entry historyEntry, snapshot Snapshot) *agentv1.PlayerAction {
	action := &agentv1.PlayerAction{
		Sequence:         entry.sequence,
		OccurredAt:       entry.occurredAt.UTC().Format(time.RFC3339),
		Kind:             entry.kind,
		LogicalSessionId: string(entry.logicalSessionID),
		TerminalId:       entry.terminalID,
		NodeId:           entry.nodeID,
		RequestId:        entry.requestID,
		Outcome:          entry.outcome,
		Reason:           entry.reason,
	}
	if entry.characterID != "" {
		action.CharacterId, action.CharacterName = string(entry.characterID), characterName(snapshot, entry.characterID)
	}
	if snapshot.Session != nil && entry.terminalID != "" {
		if terminal := terminalByID(snapshot.Session, entry.terminalID); terminal != nil {
			action.TerminalName = terminal.Name
			if entry.nodeID != "" {
				if node := findNode(&terminal.Root, entry.nodeID); node != nil {
					action.NodeName = node.Name
				}
			}
		}
	}
	return action
}

// characterName returns the current roster name of character id, or "" when
// the roster no longer holds it.
func characterName(snapshot Snapshot, id domain.CharacterID) string {
	if snapshot.Coordination == nil {
		return ""
	}
	for _, entry := range snapshot.Coordination.Roster {
		if entry.ID == id {
			return entry.Name
		}
	}
	return ""
}

// characterOf returns the character that logical session id holds in
// snapshot, with its current roster name.
func characterOf(snapshot Snapshot, id domain.LogicalSessionID) (string, string) {
	if snapshot.Coordination == nil || id == "" {
		return "", ""
	}
	for _, session := range snapshot.Coordination.Sessions {
		if session.ID != id || session.Character == nil {
			continue
		}
		characterID := session.Character.ID
		for _, entry := range snapshot.Coordination.Roster {
			if entry.ID == characterID {
				return string(characterID), entry.Name
			}
		}
		return string(characterID), strings.TrimSpace(session.Character.Name)
	}
	return "", ""
}
