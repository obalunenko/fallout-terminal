package agent

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

// fakeClock is a manual Clock. Advance runs due callbacks on the caller's
// goroutine, in due order, so tests never wait on real time.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	at      time.Time
	f       func()
	stopped bool
	fired   bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &fakeTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, timer)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if timer.fired || timer.stopped {
			return false
		}
		timer.stopped = true
		return true
	}
}

// Advance moves the clock forward by d and runs every callback that falls
// due, including callbacks armed by earlier callbacks.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		due := c.nextDueLocked(target)
		if due == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		c.now = due.at
		due.fired = true
		c.mu.Unlock()
		due.f()
	}
}

// pending returns the number of armed callbacks that have neither run nor
// been stopped.
func (c *fakeClock) pending() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	count := 0
	for _, timer := range c.timers {
		if !timer.fired && !timer.stopped {
			count++
		}
	}
	return count
}

func (c *fakeClock) nextDueLocked(target time.Time) *fakeTimer {
	var next *fakeTimer
	for _, timer := range c.timers {
		if timer.fired || timer.stopped || timer.at.After(target) {
			continue
		}
		if next == nil || timer.at.Before(next.at) {
			next = timer
		}
	}
	return next
}

// fakeRandom yields deterministic reads that never repeat: each read ends
// with a big-endian call counter.
type fakeRandom struct {
	mu    sync.Mutex
	calls uint64
}

func (r *fakeRandom) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	var counter [8]byte
	binary.BigEndian.PutUint64(counter[:], r.calls)
	for i := range p {
		p[i] = 0xa5
	}
	tail := min(len(p), len(counter))
	copy(p[len(p)-tail:], counter[len(counter)-tail:])
	return len(p), nil
}

// fakeOverseer serves a settable snapshot, status, and session check, and
// records the App calls of the reading and authoring tools.
type fakeOverseer struct {
	mu       sync.Mutex
	snapshot Snapshot
	status   Status
	check    SessionCheck
	play     PlayView
	// checkGate, when set, holds every CheckSession call until it closes.
	checkGate chan struct{}

	presentation         *privatev1.DescribePresentationResult
	preview              *privatev1.PreviewFacilityResult
	dependencies         *privatev1.InspectFacilityDependenciesResult
	presentationRequests []uint64
	previewRequests      []*privatev1.PreviewFacilityRequest
	dependencyRequests   []*privatev1.InspectFacilityDependenciesRequest
	// afterRead, when set, runs after every DescribePresentation,
	// PreviewFacility, and InspectFacilityDependencies call, without the
	// fake's lock held: a change that lands right after App's read.
	afterRead func()
	// afterSnapshot, when set, runs once after the next Snapshot call reads
	// its snapshot, without the fake's lock held: a change that lands right
	// after a guard check.
	afterSnapshot func()
	// snapshotPanics makes every Snapshot call panic, as an App with a bug
	// does.
	snapshotPanics atomic.Bool

	// saves records every SaveAuthoring call. saveResult answers them; when
	// it is nil the fake saves as App does: it checks the authoring revision
	// and installs the candidate with both revisions advanced.
	saves      []AuthoringSave
	saveResult func(AuthoringSave) domain.FacilityOperationResult

	// groupCalls records every ReplaceTerminalGroups call. groupResult
	// answers them without the fake's lock held; when it is nil the fake
	// installs the groups.
	groupCalls  []groupCall
	groupResult func(groupCall) (TerminalGroupsReplacement, error)

	// liveCalls records every live-play call in order. liveAnswer answers
	// those that return a LiveResult and playAnswer the facility ones, both
	// without the fake's lock held; when nil, App accepts.
	liveCalls  []liveCall
	liveAnswer func(liveCall) LiveResult
	playAnswer func(liveCall) domain.FacilityOperationResult

	// fileCalls records every file call in order, a session or
	// player-configuration call with its expected authoring revision last.
	// sessionAnswer and configAnswer answer those calls; when nil, the fake
	// answers as App does: it refuses a call whose expected authoring
	// revision is not the snapshot's as Stale, and otherwise accepts it: a
	// session call opens a session named after the call at its path, and a
	// player-configuration call links the file as "players.json".
	fileCalls     []liveCall
	sessionAnswer func(liveCall) SessionFile
	configAnswer  func(liveCall) PlayerConfigFile
	// reads records every ReadSessionAt path. readAnswer answers them; when
	// it is nil, the file would open.
	reads      []string
	readAnswer func(path string) SessionFile
	// savedFile, when set, is what the open session's file holds; otherwise
	// it holds domain.EncodeSession of the snapshot's session. savedErr
	// fails SavedSession, savedPath replaces the path it reports, and
	// savedDeadline records its context's deadline.
	savedFile     []byte
	savedErr      error
	savedPath     string
	savedDeadline time.Duration
	// beforeSaved, when set, runs at the start of every SavedSession call,
	// without the fake's lock held.
	beforeSaved func()
	// runCards records every WriteRunCard call. The fake writes the file to
	// disk, so FILE guards see it, unless writeErr is set.
	runCards []runCardWrite
	writeErr error

	// characterCalls records every character call in order. characterAnswer
	// answers them without the fake's lock held; when it is nil the fake
	// changes the roster as App does: it reports a moved coordination
	// revision as ErrCoordinationStale, refuses during a broadcast, gives a
	// new character an ID of its own, and keeps the ID on update.
	characterCalls  []characterCall
	characterAnswer func(characterCall) (CharacterChange, error)
}

// characterCall is one character call: the port method, the character it
// names, the profile it sends, and the coordination revision it passes.
type characterCall struct {
	method               string
	id                   domain.CharacterID
	profile              CharacterProfile
	coordinationRevision uint64
}

// runCardWrite is one WriteRunCard call.
type runCardWrite struct {
	path string
	data []byte
}

// liveCall is one live-play call: the port method and its arguments.
type liveCall struct {
	method string
	args   []any
}

// groupCall is one ReplaceTerminalGroups call.
type groupCall struct {
	groups               []domain.TerminalGroup
	document             uint64
	sessionRevision      uint64
	coordinationRevision uint64
}

func (o *fakeOverseer) DescribePresentation(expectedAuthoringRevision uint64) *privatev1.DescribePresentationResult {
	o.mu.Lock()
	o.presentationRequests = append(o.presentationRequests, expectedAuthoringRevision)
	result := proto.CloneOf(o.presentation)
	o.mu.Unlock()
	o.read()
	return result
}

func (o *fakeOverseer) PreviewFacility(request *privatev1.PreviewFacilityRequest) *privatev1.PreviewFacilityResult {
	o.mu.Lock()
	o.previewRequests = append(o.previewRequests, proto.CloneOf(request))
	result := proto.CloneOf(o.preview)
	o.mu.Unlock()
	o.read()
	return result
}

func (o *fakeOverseer) InspectFacilityDependencies(
	request *privatev1.InspectFacilityDependenciesRequest,
) *privatev1.InspectFacilityDependenciesResult {
	o.mu.Lock()
	o.dependencyRequests = append(o.dependencyRequests, proto.CloneOf(request))
	result := proto.CloneOf(o.dependencies)
	o.mu.Unlock()
	o.read()
	return result
}

// read runs afterRead, if set.
func (o *fakeOverseer) read() {
	o.mu.Lock()
	after := o.afterRead
	o.mu.Unlock()
	if after != nil {
		after()
	}
}

func (o *fakeOverseer) SaveAuthoring(_ context.Context, save AuthoringSave) domain.FacilityOperationResult {
	o.mu.Lock()
	defer o.mu.Unlock()
	basis := save.Basis
	save.Session = domain.CloneSession(save.Session)
	save.Basis = Basis{}
	o.saves = append(o.saves, save)
	if !basis.Holds(o.snapshot) {
		// App refuses a save whose basis moved before it applies.
		return domain.FacilityOperationResult{CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureStaleRevision}
	}
	if o.saveResult != nil {
		return o.saveResult(save)
	}
	current := o.snapshot
	if current.Session == nil {
		return domain.FacilityOperationResult{
			CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded,
		}
	}
	if save.ExpectedAuthoringRevision != current.AuthoringRevision {
		return domain.FacilityOperationResult{
			CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureStaleRevision,
			SessionRevision: current.SessionRevision, AuthoringRevision: current.AuthoringRevision,
			Session: current.Session,
		}
	}
	session := domain.CloneSession(save.Session)
	current.Session = &session
	current.SessionRevision++
	current.AuthoringRevision++
	o.snapshot = current
	return domain.FacilityOperationResult{
		OK: true, Changed: true, CorrelationID: save.CorrelationID,
		SessionRevision: current.SessionRevision, AuthoringRevision: current.AuthoringRevision, Session: &session,
	}
}

func (o *fakeOverseer) ReplaceTerminalGroups(
	_ context.Context, groups []domain.TerminalGroup, document, sessionRevision, coordinationRevision uint64, basis Basis,
) (TerminalGroupsReplacement, error) {
	call := groupCall{
		groups: domain.CloneTerminalGroups(groups), document: document, sessionRevision: sessionRevision,
		coordinationRevision: coordinationRevision,
	}
	o.mu.Lock()
	o.groupCalls = append(o.groupCalls, call)
	answer := o.groupResult
	holds := basis.Holds(o.snapshot)
	o.mu.Unlock()
	if !holds {
		// App checks the basis first and applies nothing.
		return TerminalGroupsReplacement{Error: "the session changed after the command was decided"}, nil
	}
	if answer != nil {
		return answer(call)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	current := o.snapshot
	session := domain.CloneSession(*current.Session)
	session.TerminalGroups = domain.CloneTerminalGroups(groups)
	current.Session = &session
	current.SessionRevision++
	current.AuthoringRevision++
	o.snapshot = current
	return TerminalGroupsReplacement{OK: true, SessionRevision: current.SessionRevision, Session: &session}, nil
}

func (o *fakeOverseer) recordLive(method string, args ...any) LiveResult {
	call := liveCall{method: method, args: args}
	o.mu.Lock()
	o.liveCalls = append(o.liveCalls, call)
	answer := o.liveAnswer
	o.mu.Unlock()
	if answer == nil {
		return LiveResult{OK: true}
	}
	return answer(call)
}

func (o *fakeOverseer) recordPlay(method string, payload any, correlationID string) domain.FacilityOperationResult {
	var basis Basis
	if play, ok := payload.(FacilityPlay); ok {
		// The call is recorded without its basis, which App checks first.
		basis, play.Basis = play.Basis, Basis{}
		payload = play
	}
	call := liveCall{method: method, args: []any{payload}}
	o.mu.Lock()
	o.liveCalls = append(o.liveCalls, call)
	answer := o.playAnswer
	holds := basis.Holds(o.snapshot)
	o.mu.Unlock()
	if !holds {
		return domain.FacilityOperationResult{CorrelationID: correlationID, Failure: domain.FacilityFailureStaleRevision}
	}
	if answer == nil {
		return domain.FacilityOperationResult{OK: true, Changed: true, CorrelationID: correlationID}
	}
	return answer(call)
}

func (o *fakeOverseer) recordedLiveCalls() []liveCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.liveCalls)
}

func (o *fakeOverseer) StartBroadcast(context.Context) LiveResult {
	return o.recordLive("StartBroadcast")
}

func (o *fakeOverseer) EndBroadcast(context.Context) LiveResult { return o.recordLive("EndBroadcast") }

func (o *fakeOverseer) RequestTerminalActivation(_ context.Context, terminalID string) LiveResult {
	return o.recordLive("RequestTerminalActivation", terminalID)
}

func (o *fakeOverseer) RequestTerminalClear(context.Context) LiveResult {
	return o.recordLive("RequestTerminalClear")
}

func (o *fakeOverseer) ResolveTerminalSwitch(_ context.Context, switchID string, choice domain.TerminalSwitchChoice) LiveResult {
	return o.recordLive("ResolveTerminalSwitch", switchID, choice)
}

func (o *fakeOverseer) ResolveCommandExecution(_ context.Context, requestID string, decision domain.CommandExecutionDecision) LiveResult {
	return o.recordLive("ResolveCommandExecution", requestID, decision)
}

func (o *fakeOverseer) ResolveTerminalNavigation(_ context.Context, requestID string, decision domain.TerminalNavigationDecision) LiveResult {
	return o.recordLive("ResolveTerminalNavigation", requestID, decision)
}

func (o *fakeOverseer) ApplyFacilityDeviceTransition(_ context.Context, play FacilityPlay) domain.FacilityOperationResult {
	return o.recordPlay("ApplyFacilityDeviceTransition", play, play.CorrelationID)
}

func (o *fakeOverseer) ForceFacilityDeviceState(_ context.Context, play FacilityPlay) domain.FacilityOperationResult {
	return o.recordPlay("ForceFacilityDeviceState", play, play.CorrelationID)
}

func (o *fakeOverseer) SetFacilityConditionActive(_ context.Context, play FacilityPlay) domain.FacilityOperationResult {
	return o.recordPlay("SetFacilityConditionActive", play, play.CorrelationID)
}

func (o *fakeOverseer) ResetFacilityDevice(_ context.Context, play FacilityPlay) domain.FacilityOperationResult {
	return o.recordPlay("ResetFacilityDevice", play, play.CorrelationID)
}

func (o *fakeOverseer) ResetScene(_ context.Context, reset SceneReset) domain.FacilityOperationResult {
	return o.recordPlay("ResetScene", reset, reset.CorrelationID)
}

func (o *fakeOverseer) ResetCommandState(_ context.Context, terminalID, commandID string, expectedDocument uint64) LiveResult {
	return o.recordLive("ResetCommandState", terminalID, commandID, expectedDocument)
}

func (o *fakeOverseer) ResetFailedHack(_ context.Context, terminalID string, decided HackTarget) LiveResult {
	return o.recordLive("ResetFailedHack", terminalID, decided)
}

func (o *fakeOverseer) ForceHackSuccess(_ context.Context, decided HackTarget) LiveResult {
	return o.recordLive("ForceHackSuccess", decided)
}

func (o *fakeOverseer) SetActiveController(_ context.Context, sessionID domain.LogicalSessionID) LiveResult {
	return o.recordLive("SetActiveController", sessionID)
}

func (o *fakeOverseer) AssignCharacter(_ context.Context, sessionID domain.LogicalSessionID, characterID domain.CharacterID) LiveResult {
	return o.recordLive("AssignCharacter", sessionID, characterID)
}

func (o *fakeOverseer) ReleaseCharacter(_ context.Context, sessionID domain.LogicalSessionID) LiveResult {
	return o.recordLive("ReleaseCharacter", sessionID)
}

func (o *fakeOverseer) MoveCharacter(_ context.Context, characterID domain.CharacterID, toSessionID domain.LogicalSessionID) LiveResult {
	return o.recordLive("MoveCharacter", characterID, toSessionID)
}

func (o *fakeOverseer) RenameLogicalSession(_ context.Context, sessionID domain.LogicalSessionID, fallbackName string, basis Basis) LiveResult {
	o.mu.Lock()
	holds := basis.Holds(o.snapshot)
	o.mu.Unlock()
	result := o.recordLive("RenameLogicalSession", sessionID, fallbackName)
	if !holds {
		// App checks the basis first and applies nothing.
		return LiveResult{Error: "the session changed after the command was decided"}
	}
	return result
}

func (o *fakeOverseer) savedSessions() []AuthoringSave {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.saves)
}

func (o *fakeOverseer) recordedGroupCalls() []groupCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.groupCalls)
}

func (o *fakeOverseer) Status() Status {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.status
}

func (o *fakeOverseer) setStatus(status Status) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.status = status
}

func (o *fakeOverseer) CheckSession() SessionCheck {
	o.mu.Lock()
	gate := o.checkGate
	o.mu.Unlock()
	if gate != nil {
		<-gate
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.check
}

func (o *fakeOverseer) Snapshot() Snapshot {
	if o.snapshotPanics.Load() {
		panic("the state failed unexpectedly")
	}
	o.mu.Lock()
	snapshot, after := o.snapshot, o.afterSnapshot
	o.afterSnapshot = nil
	o.mu.Unlock()
	if after != nil {
		after()
	}
	return snapshot
}

// changeAfterNextSnapshot makes the state change right after the next
// Snapshot call has read it: change runs then, without the fake's lock.
func (o *fakeOverseer) changeAfterNextSnapshot(change func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.afterSnapshot = change
}

func (o *fakeOverseer) PlayView() PlayView {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.play
}

func (o *fakeOverseer) setPlay(view PlayView) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.play = view
}

func (o *fakeOverseer) set(snapshot Snapshot) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.snapshot = snapshot
}

// snapshotNow returns the fake's state without running a pending
// afterSnapshot change, as a test reads it.
func (o *fakeOverseer) snapshotNow() Snapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snapshot
}

type logRecord struct {
	event  string
	fields map[string]any
}

// recordingSink keeps every record it receives.
type recordingSink struct {
	mu      sync.Mutex
	records []logRecord
}

func (s *recordingSink) Log(_ context.Context, event string, fields map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records = append(s.records, logRecord{event: event, fields: fields})
}

func (s *recordingSink) events(event string) []logRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []logRecord
	for _, record := range s.records {
		if record.event == event {
			matched = append(matched, record)
		}
	}
	return matched
}

func (s *recordingSink) all() []logRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.records)
}

// panickingSink fails on every record.
type panickingSink struct{}

func (panickingSink) Log(context.Context, string, map[string]any) {
	panic("log sink unavailable")
}

// recordingCards keeps every card list it receives.
type recordingCards struct {
	mu        sync.Mutex
	published [][]Card
	// panics makes PublishCards panic, as a card sink with a bug does.
	panics atomic.Bool
}

func (c *recordingCards) PublishCards(cards []Card) {
	if c.panics.Load() {
		panic("the card sink failed unexpectedly")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.published = append(c.published, cards)
}

func (c *recordingCards) last() []Card {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.published) == 0 {
		return nil
	}
	return c.published[len(c.published)-1]
}

func (o *fakeOverseer) recordFile(method string, args ...any) liveCall {
	call := liveCall{method: method, args: args}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.fileCalls = append(o.fileCalls, call)
	return call
}

func (o *fakeOverseer) recordedFileCalls() []liveCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.fileCalls)
}

// sessionFile answers an open or create call. By default App refuses a
// stale expected authoring revision and otherwise opens a session named name
// at path, which becomes the snapshot's session.
func (o *fakeOverseer) sessionFile(call liveCall, path, name string, expectedAuthoringRevision uint64) SessionFile {
	o.mu.Lock()
	answer := o.sessionAnswer
	o.mu.Unlock()
	if answer != nil {
		return answer(call)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if expectedAuthoringRevision != o.snapshot.AuthoringRevision {
		return SessionFile{Stale: true}
	}
	session := domain.Session{Version: 1, Name: name, Terminals: []domain.Terminal{}}
	o.snapshot.Session = &session
	o.snapshot.SessionRevision = 0
	o.snapshot.AuthoringRevision = 1
	o.status.SessionPath = path
	return SessionFile{OK: true, Path: path, Session: &session}
}

func (o *fakeOverseer) OpenSessionAt(_ context.Context, path string, expectedAuthoringRevision uint64) SessionFile {
	call := o.recordFile("OpenSessionAt", path, expectedAuthoringRevision)
	return o.sessionFile(call, path, "Открытая", expectedAuthoringRevision)
}

func (o *fakeOverseer) ReadSessionAt(path string) SessionFile {
	o.mu.Lock()
	o.reads = append(o.reads, path)
	answer := o.readAnswer
	o.mu.Unlock()
	if answer != nil {
		return answer(path)
	}
	return SessionFile{OK: true, Path: path}
}

func (o *fakeOverseer) recordedReads() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.reads)
}

func (o *fakeOverseer) CreateSessionAt(_ context.Context, path, name string, expectedAuthoringRevision uint64) SessionFile {
	call := o.recordFile("CreateSessionAt", path, name, expectedAuthoringRevision)
	return o.sessionFile(call, path, name, expectedAuthoringRevision)
}

func (o *fakeOverseer) playerConfigFile(call liveCall, path string, expectedAuthoringRevision uint64) PlayerConfigFile {
	o.mu.Lock()
	answer := o.configAnswer
	stale := expectedAuthoringRevision != o.snapshot.AuthoringRevision
	o.mu.Unlock()
	switch {
	case answer != nil:
		return answer(call)
	case stale:
		return PlayerConfigFile{Stale: true}
	}
	return PlayerConfigFile{OK: true, Path: path, Reference: "players.json"}
}

func (o *fakeOverseer) OpenPlayerConfigAt(_ context.Context, path string, expectedAuthoringRevision uint64) PlayerConfigFile {
	call := o.recordFile("OpenPlayerConfigAt", path, expectedAuthoringRevision)
	return o.playerConfigFile(call, path, expectedAuthoringRevision)
}

func (o *fakeOverseer) CreatePlayerConfigAt(_ context.Context, path, name string, expectedAuthoringRevision uint64) PlayerConfigFile {
	call := o.recordFile("CreatePlayerConfigAt", path, name, expectedAuthoringRevision)
	return o.playerConfigFile(call, path, expectedAuthoringRevision)
}

func (o *fakeOverseer) SavedSession(ctx context.Context) (SavedSession, error) {
	o.recordFile("SavedSession")
	o.mu.Lock()
	before := o.beforeSaved
	o.mu.Unlock()
	if before != nil {
		before()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if deadline, ok := ctx.Deadline(); ok {
		o.savedDeadline = time.Until(deadline)
	}
	if o.savedErr != nil {
		return SavedSession{}, o.savedErr
	}
	if o.snapshot.Session == nil {
		return SavedSession{}, errors.New("no session is open")
	}
	session := domain.CloneSession(*o.snapshot.Session)
	file := o.savedFile
	if file == nil {
		encoded, err := domain.EncodeSession(session)
		if err != nil {
			return SavedSession{}, err
		}
		file = encoded
	}
	path := o.status.SessionPath
	if o.savedPath != "" {
		path = o.savedPath
	}
	return SavedSession{
		Path: path, Session: session, Document: o.snapshot.Document, AuthoringRevision: o.snapshot.AuthoringRevision,
		File: slices.Clone(file),
	}, nil
}

func (o *fakeOverseer) WriteRunCard(_ context.Context, path string, data []byte) error {
	o.recordFile("WriteRunCard", path)
	o.mu.Lock()
	defer o.mu.Unlock()
	o.runCards = append(o.runCards, runCardWrite{path: path, data: slices.Clone(data)})
	if o.writeErr != nil {
		return o.writeErr
	}
	return os.WriteFile(path, data, 0o600)
}

func (o *fakeOverseer) writtenRunCards() []runCardWrite {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.runCards)
}

func (o *fakeOverseer) AddCharacter(_ context.Context, profile CharacterProfile, coordinationRevision uint64) (CharacterChange, error) {
	return o.changeRoster(characterCall{method: "AddCharacter", profile: profile, coordinationRevision: coordinationRevision})
}

func (o *fakeOverseer) UpdateCharacter(
	_ context.Context, characterID domain.CharacterID, profile CharacterProfile, coordinationRevision uint64,
) (CharacterChange, error) {
	return o.changeRoster(characterCall{
		method: "UpdateCharacter", id: characterID, profile: profile, coordinationRevision: coordinationRevision,
	})
}

func (o *fakeOverseer) DeleteCharacter(_ context.Context, characterID domain.CharacterID, coordinationRevision uint64) (CharacterChange, error) {
	return o.changeRoster(characterCall{method: "DeleteCharacter", id: characterID, coordinationRevision: coordinationRevision})
}

// changeRoster records call and answers it with characterAnswer or, when
// that is nil, as App does.
func (o *fakeOverseer) changeRoster(call characterCall) (CharacterChange, error) {
	o.mu.Lock()
	o.characterCalls = append(o.characterCalls, call)
	answer := o.characterAnswer
	o.mu.Unlock()
	if answer != nil {
		return answer(call)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	coordination := domain.CloneMasterCoordinationState(o.snapshot.Coordination)
	switch {
	case call.coordinationRevision != coordination.Revision:
		return CharacterChange{}, ErrCoordinationStale
	case coordination.Broadcast != nil:
		return CharacterChange{Error: "player roster cannot change during a broadcast", Roster: coordination.Roster}, nil
	}
	index := slices.IndexFunc(coordination.Roster, func(entry domain.MasterRosterEntry) bool { return entry.ID == call.id })
	if call.method != "AddCharacter" && index < 0 {
		return CharacterChange{Error: fmt.Sprintf("character %q does not exist", call.id), Roster: coordination.Roster}, nil
	}
	entry := domain.MasterRosterEntry{
		ID: call.id, Name: call.profile.Name, Intelligence: call.profile.Intelligence,
		HackerPerkAvailable: call.profile.HackerPerkAvailable,
	}
	switch call.method {
	case "AddCharacter":
		entry.ID = domain.CharacterID(fmt.Sprintf("c-new-%d", coordination.Revision))
		coordination.Roster = append(coordination.Roster, entry)
	case "UpdateCharacter":
		entry.ClaimedBySessionID = coordination.Roster[index].ClaimedBySessionID
		coordination.Roster[index] = entry
	case "DeleteCharacter":
		coordination.Roster = slices.Delete(coordination.Roster, index, index+1)
	}
	coordination.Revision++
	o.snapshot.Coordination = coordination
	return CharacterChange{OK: true, Roster: slices.Clone(coordination.Roster)}, nil
}

func (o *fakeOverseer) recordedCharacterCalls() []characterCall {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.characterCalls)
}
