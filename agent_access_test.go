package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/mcp"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
	agentaccessv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agentaccess/v1"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
	tunnelservice "github.com/obalunenko/Fallout-Terminal/v2/internal/tunnel"
)

const (
	agentTestAddress  = "127.0.0.1:3691"
	agentTestEndpoint = "http://127.0.0.1:3691/mcp"
)

var agentKeyPattern = regexp.MustCompile(`ftk_[A-Za-z0-9_-]{43}`)

// fakeAgentKeyStore is an in-memory agentKeyStore with injectable failures.
// Like the platform store, it refuses every call whose context has ended.
type fakeAgentKeyStore struct {
	mu          sync.Mutex
	key         []byte
	presenceErr error
	replaceErr  error
	readErr     error
	deleteErr   error
	deletes     int
}

func (s *fakeAgentKeyStore) Presence(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.presenceErr != nil {
		return false, s.presenceErr
	}
	return s.key != nil, nil
}

func (s *fakeAgentKeyStore) Replace(ctx context.Context, key []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.replaceErr != nil {
		return s.replaceErr
	}
	s.key = append([]byte(nil), key...)
	return nil
}

func (s *fakeAgentKeyStore) Delete(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deletes++
	if s.deleteErr != nil {
		return s.deleteErr
	}
	s.key = nil
	return nil
}

func (s *fakeAgentKeyStore) WithKey(ctx context.Context, use func([]byte) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	if s.readErr != nil {
		defer s.mu.Unlock()
		return s.readErr
	}
	if s.key == nil {
		s.mu.Unlock()
		return tunnelservice.ErrSecretStoreUnavailable
	}
	key := append([]byte(nil), s.key...)
	s.mu.Unlock()
	defer clear(key)
	return use(key)
}

func (s *fakeAgentKeyStore) stored() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.key)
}

// memoryAgentAccessSettings is an in-memory agentAccessSettingsStore.
// saveErr fails every save; refuse, when set, fails the saves it returns an
// error for.
type memoryAgentAccessSettings struct {
	mu          sync.Mutex
	preferences agentAccessPreferences
	loadErr     error
	saveErr     error
	refuse      func(agentAccessPreferences) error
	saves       []agentAccessPreferences
}

func (s *memoryAgentAccessSettings) Load() (agentAccessPreferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadErr != nil {
		return defaultAgentAccessPreferences(), s.loadErr
	}
	if s.preferences.Version == 0 {
		return defaultAgentAccessPreferences(), nil
	}
	return s.preferences, nil
}

func (s *memoryAgentAccessSettings) Save(preferences agentAccessPreferences) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saveErr != nil {
		return s.saveErr
	}
	if s.refuse != nil {
		if err := s.refuse(preferences); err != nil {
			return err
		}
	}
	s.preferences = preferences
	s.saves = append(s.saves, preferences)
	return nil
}

func (s *memoryAgentAccessSettings) current() agentAccessPreferences {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.preferences
}

// agentTestListen binds an ephemeral loopback port whatever address it is
// asked for, and records the requested address and the bound one. called,
// when set, runs on every bind.
type agentTestListen struct {
	mu        sync.Mutex
	err       error
	called    func()
	requested []string
	bound     string
}

func (l *agentTestListen) listen(address string) (net.Listener, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.called != nil {
		l.called()
	}
	l.requested = append(l.requested, address)
	if l.err != nil {
		return nil, l.err
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	l.bound = listener.Addr().String()
	return listener, nil
}

func (l *agentTestListen) boundAddress() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.bound
}

// agentTestOverseer serves an empty runtime state.
type agentTestOverseer struct{}

func (agentTestOverseer) CheckSession() agent.SessionCheck { return agent.SessionCheck{} }

func (agentTestOverseer) Snapshot() agent.Snapshot { return agent.Snapshot{} }

func (agentTestOverseer) Status() agent.Status {
	return agent.Status{PublicAccess: agent.PublicAccessOff}
}

// The App calls below answer as App does with no session open.

func (agentTestOverseer) DescribePresentation(uint64) *privatev1.DescribePresentationResult {
	return &privatev1.DescribePresentationResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
}

func (agentTestOverseer) PlayView() agent.PlayView { return agent.PlayView{} }

func (agentTestOverseer) PreviewFacility(*privatev1.PreviewFacilityRequest) *privatev1.PreviewFacilityResult {
	return &privatev1.PreviewFacilityResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
}

func (agentTestOverseer) InspectFacilityDependencies(
	*privatev1.InspectFacilityDependenciesRequest,
) *privatev1.InspectFacilityDependenciesResult {
	return &privatev1.InspectFacilityDependenciesResult{
		Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED,
	}
}

func (agentTestOverseer) SaveAuthoring(_ context.Context, save agent.AuthoringSave) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) ReplaceTerminalGroups(context.Context, []domain.TerminalGroup, uint64, uint64, uint64, agent.Basis) (agent.TerminalGroupsReplacement, error) {
	return agent.TerminalGroupsReplacement{Error: "coordination service is unavailable"}, nil
}

func (agentTestOverseer) StartBroadcast(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) EndBroadcast(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) RequestTerminalActivation(context.Context, string) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) RequestTerminalClear(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) ResetCommandState(context.Context, string, string, uint64) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) ResetFailedHack(context.Context, string, agent.HackTarget) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) ForceHackSuccess(context.Context, agent.HackTarget) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) SetActiveController(context.Context, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}
func (agentTestOverseer) ReleaseCharacter(context.Context, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) ResolveTerminalSwitch(context.Context, string, domain.TerminalSwitchChoice) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) ResolveCommandExecution(context.Context, string, domain.CommandExecutionDecision) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) ResolveTerminalNavigation(context.Context, string, domain.TerminalNavigationDecision) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) AssignCharacter(context.Context, domain.LogicalSessionID, domain.CharacterID) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) MoveCharacter(context.Context, domain.CharacterID, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) RenameLogicalSession(context.Context, domain.LogicalSessionID, string, agent.Basis) agent.LiveResult {
	return agent.LiveResult{Error: "coordination service is unavailable"}
}

func (agentTestOverseer) ApplyFacilityDeviceTransition(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) ForceFacilityDeviceState(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) SetFacilityConditionActive(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) ResetFacilityDevice(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) ResetScene(_ context.Context, reset agent.SceneReset) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: reset.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (agentTestOverseer) OpenSessionAt(context.Context, string, uint64) agent.SessionFile {
	return agent.SessionFile{Error: "session service is unavailable"}
}

func (agentTestOverseer) ReadSessionAt(string) agent.SessionFile {
	return agent.SessionFile{Error: "session service is unavailable"}
}

func (agentTestOverseer) CreateSessionAt(context.Context, string, string, uint64) agent.SessionFile {
	return agent.SessionFile{Error: "session service is unavailable"}
}

func (agentTestOverseer) OpenPlayerConfigAt(context.Context, string, uint64) agent.PlayerConfigFile {
	return agent.PlayerConfigFile{Error: "there is no active session"}
}

func (agentTestOverseer) CreatePlayerConfigAt(context.Context, string, string, uint64) agent.PlayerConfigFile {
	return agent.PlayerConfigFile{Error: "there is no active session"}
}

func (agentTestOverseer) SavedSession(context.Context) (agent.SavedSession, error) {
	return agent.SavedSession{}, errors.New("no session is open")
}

func (agentTestOverseer) WriteRunCard(context.Context, string, []byte) error {
	return errors.New("no session is open")
}

func (agentTestOverseer) AddCharacter(context.Context, agent.CharacterProfile, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "coordination service is unavailable"}, nil
}

func (agentTestOverseer) UpdateCharacter(context.Context, domain.CharacterID, agent.CharacterProfile, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "coordination service is unavailable"}, nil
}

func (agentTestOverseer) DeleteCharacter(context.Context, domain.CharacterID, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "coordination service is unavailable"}, nil
}

type agentTestRecord struct {
	event  string
	fields map[string]any
}

// recordingAgentLog keeps every agent.* record.
type recordingAgentLog struct {
	mu      sync.Mutex
	records []agentTestRecord
	// observe, when set, sees each record after it is kept, outside the
	// lock, on the goroutine that logged it.
	observe func(agentTestRecord)
}

func (l *recordingAgentLog) Log(_ context.Context, event string, fields map[string]any) {
	record := agentTestRecord{event: event, fields: maps.Clone(fields)}
	l.mu.Lock()
	l.records = append(l.records, record)
	observe := l.observe
	l.mu.Unlock()
	if observe != nil {
		observe(record)
	}
}

// recordFields returns the fields of records, in order.
func recordFields(records []agentTestRecord) []map[string]any {
	fields := make([]map[string]any, len(records))
	for index, record := range records {
		fields[index] = record.fields
	}
	return fields
}

func (l *recordingAgentLog) setObserver(observe func(agentTestRecord)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.observe = observe
}

func (l *recordingAgentLog) events(event string) []agentTestRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []agentTestRecord
	for _, record := range l.records {
		if record.event == event {
			matched = append(matched, record)
		}
	}
	return matched
}

func (l *recordingAgentLog) dump() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprintf("%#v", l.records)
}

// agentManualClock moves only when Advance is called and runs due callbacks
// on the caller's goroutine.
type agentManualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*agentManualTimer
}

type agentManualTimer struct {
	at   time.Time
	f    func()
	done bool
}

func newAgentManualClock() *agentManualClock {
	return &agentManualClock{now: time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)}
}

func (c *agentManualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *agentManualClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &agentManualTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, timer)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		stopped := !timer.done
		timer.done = true
		return stopped
	}
}

func (c *agentManualClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *agentManualTimer
		for _, timer := range c.timers {
			if !timer.done && !timer.at.After(target) && (next == nil || timer.at.Before(next.at)) {
				next = timer
			}
		}
		if next == nil {
			c.now = target
			c.mu.Unlock()
			return
		}
		c.now = next.at
		next.done = true
		c.mu.Unlock()
		next.f()
	}
}

// agentAccessHarness composes a controller with a real agent.Service and MCP
// handler over a fake key store, in-memory settings, and an ephemeral
// loopback listener. keyStore, when set, wraps keys as the controller's
// store.
type agentAccessHarness struct {
	keys       *fakeAgentKeyStore
	keyStore   agentKeyStore
	settings   *memoryAgentAccessSettings
	listen     *agentTestListen
	service    *agent.Service
	serviceLog *recordingAgentLog
	accessLog  *recordingAgentLog
	clock      agent.Clock
	cards      agent.CardSink
	controller *agentAccessController
	stopped    atomic.Int32

	mu        sync.Mutex
	published []agentAccessStatus
	// beforeRecord, when set, runs once before the next publication is
	// recorded, on the publishing goroutine.
	beforeRecord func()
}

type agentAccessHarnessOption func(*agentAccessHarness)

func withAgentClock(clock agent.Clock) agentAccessHarnessOption {
	return func(h *agentAccessHarness) { h.clock = clock }
}

func withAgentCards(cards agent.CardSink) agentAccessHarnessOption {
	return func(h *agentAccessHarness) { h.cards = cards }
}

// withAgentService composes the controller over service, for example one
// that serves a real App, in place of a new one over agentTestOverseer.
func withAgentService(service *agent.Service) agentAccessHarnessOption {
	return func(h *agentAccessHarness) { h.service = service }
}

// withAgentBlockingKeys composes the controller over a store that wraps the
// harness's key store and holds one call when asked; see
// blockingAgentKeyStore.
func withAgentBlockingKeys(store *blockingAgentKeyStore) agentAccessHarnessOption {
	return func(h *agentAccessHarness) {
		store.fakeAgentKeyStore = h.keys
		h.keyStore = store
	}
}

// withAgentStoresOf composes the controller over the key store, settings,
// and address of earlier, as the application does after a restart.
func withAgentStoresOf(earlier *agentAccessHarness) agentAccessHarnessOption {
	return func(h *agentAccessHarness) {
		h.keys, h.settings, h.listen = earlier.keys, earlier.settings, earlier.listen
	}
}

func newAgentAccessHarness(t *testing.T, options ...agentAccessHarnessOption) *agentAccessHarness {
	t.Helper()
	h := &agentAccessHarness{
		keys:       &fakeAgentKeyStore{},
		settings:   &memoryAgentAccessSettings{},
		listen:     &agentTestListen{},
		serviceLog: &recordingAgentLog{},
		accessLog:  &recordingAgentLog{},
		clock:      agent.SystemClock(),
	}
	for _, option := range options {
		option(h)
	}
	if h.service == nil {
		h.service = agent.NewService(agent.Options{Overseer: agentTestOverseer{}, Log: h.serviceLog, Cards: h.cards})
	}
	manifest, err := playbooks.New("9.9.9")
	require.NoError(t, err)
	verifier := &mcp.AccessVerifier{}
	var keys agentKeyStore = h.keys
	if h.keyStore != nil {
		keys = h.keyStore
	}
	h.controller, err = newAgentAccessController(agentAccessConfig{
		Address:  agentTestAddress,
		Settings: h.settings,
		Keys:     keys,
		Service:  h.service,
		Verifier: verifier,
		NewEndpoint: func(callbacks mcp.Callbacks) (agentEndpoint, error) {
			return mcp.NewHandler(
				mcp.Config{Address: agentTestAddress, ApplicationVersion: "9.9.9"},
				mcp.Deps{Service: h.service, Verifier: verifier, Playbooks: manifest, Log: h.accessLog, Clock: h.clock},
				callbacks,
			)
		},
		Listen:            h.listen.listen,
		Clock:             h.clock,
		Log:               h.accessLog,
		Publish:           h.record,
		StopStateDelivery: func() { h.stopped.Add(1) },
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		assert.NoError(t, h.controller.Shutdown(ctx))
	})
	return h
}

func (h *agentAccessHarness) record(status agentAccessStatus) {
	h.mu.Lock()
	before := h.beforeRecord
	h.beforeRecord = nil
	h.mu.Unlock()
	if before != nil {
		before()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.published = append(h.published, status)
}

// holdNextPublication makes the next publication wait in the Publish
// callback until release, as a slow event delivery would. entered closes
// once it waits.
func (h *agentAccessHarness) holdNextPublication(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	waiting := make(chan struct{})
	gate := make(chan struct{})
	release = sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.beforeRecord = func() {
		close(waiting)
		<-gate
	}
	return waiting, release
}

// failedPublications returns the published statuses that read FAILED.
func (h *agentAccessHarness) failedPublications() []agentAccessStatus {
	var failed []agentAccessStatus
	for _, status := range h.publications() {
		if status.State == agentAccessFailed {
			failed = append(failed, status)
		}
	}
	return failed
}

func (h *agentAccessHarness) publications() []agentAccessStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]agentAccessStatus(nil), h.published...)
}

func (h *agentAccessHarness) register(t *testing.T, tool string, handler agent.Handler) {
	t.Helper()
	require.NoError(t, h.service.Register(tool, handler))
}

// enable runs Enable at the current revision and requires success.
func (h *agentAccessHarness) enable(t *testing.T) agentAccessResult {
	t.Helper()
	result := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
	require.True(t, result.OK, "enable: %v", result.ErrorCategory)
	return result
}

// client returns an MCP client of the running listener that presents key.
func (h *agentAccessHarness) client(t *testing.T, key string) *agentMCPClient {
	t.Helper()
	bound := h.listen.boundAddress()
	require.NotEmpty(t, bound, "the listener is not bound")
	return newAgentMCPClient(t, "http://"+bound+mcp.EndpointPath, agentTestAddress, key)
}

// commandKey extracts the access key from a connection command.
func commandKey(t *testing.T, command string) string {
	t.Helper()
	keys := agentKeyPattern.FindAllString(command, -1)
	require.Len(t, keys, 1, "the command must carry exactly one key")
	return keys[0]
}

// agentMCPClient sends MCP 2026-07-28 requests with every admission header.
type agentMCPClient struct {
	url  string
	host string
	key  string
	http *http.Client
	next atomic.Int64
}

func newAgentMCPClient(t *testing.T, url, host, key string) *agentMCPClient {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &agentMCPClient{url: url, host: host, key: key, http: &http.Client{Transport: transport}}
}

func (c *agentMCPClient) request(t *testing.T, ctx context.Context, method string, params, capabilities map[string]any) *http.Request {
	t.Helper()
	if capabilities == nil {
		capabilities = map[string]any{}
	}
	full := map[string]any{"_meta": map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcp.ProtocolVersion,
		"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "claude-code", "version": "2.1.400"},
		"io.modelcontextprotocol/clientCapabilities": capabilities,
	}}
	maps.Copy(full, params)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.next.Add(1), "method": method, "params": full})
	require.NoError(t, err)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, strings.NewReader(string(body)))
	require.NoError(t, err)
	req.Host = c.host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	req.Header.Set("MCP-Protocol-Version", mcp.ProtocolVersion)
	req.Header.Set("Mcp-Method", method)
	for _, field := range []string{"name", "taskId", "uri"} {
		if value, ok := params[field].(string); ok {
			req.Header.Set("Mcp-Name", value)
		}
	}
	return req
}

// send performs req and returns the status and the decoded JSON body (nil
// when the body is not JSON).
func (c *agentMCPClient) send(t *testing.T, req *http.Request) (int, map[string]any) {
	t.Helper()
	resp, err := c.http.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return resp.StatusCode, body
}

func (c *agentMCPClient) call(t *testing.T, method string, params, capabilities map[string]any) (int, map[string]any) {
	t.Helper()
	return c.send(t, c.request(t, t.Context(), method, params, capabilities))
}

// agentListenStream is an open subscriptions/listen stream.
type agentListenStream struct {
	resp   *http.Response
	reader *bufio.Reader
}

// listen opens a stream and reads its acknowledgement.
func (c *agentMCPClient) listen(t *testing.T) *agentListenStream {
	t.Helper()
	resp, err := c.http.Do(c.request(t, t.Context(), "subscriptions/listen", nil, nil))
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	stream := &agentListenStream{resp: resp, reader: bufio.NewReader(resp.Body)}
	event := stream.next(t)
	require.Contains(t, event, "notifications/subscriptions/acknowledged")
	return stream
}

// next returns the data of the next SSE event, skipping keep-alive comments,
// or "" at the end of the stream.
func (s *agentListenStream) next(t *testing.T) string {
	t.Helper()
	var data strings.Builder
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			return data.String()
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "" && data.Len() > 0:
			return data.String()
		case strings.HasPrefix(line, "data: "):
			data.WriteString(strings.TrimPrefix(line, "data: "))
		}
	}
}

// requireEnds reads the stream to its end, which must come within 2 s.
func (s *agentListenStream) requireEnds(t *testing.T) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, s.reader)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the listen stream did not end")
	}
}

func rpcErrorCode(body map[string]any) float64 {
	errObj, _ := body["error"].(map[string]any)
	code, _ := errObj["code"].(float64)
	return code
}

func resultField(body map[string]any, field string) any {
	result, _ := body["result"].(map[string]any)
	return result[field]
}

// blockingWait returns a wait_for_game_event handler whose wait runs until it
// is cancelled. Each wait signals entered when it starts.
func blockingWait(entered chan<- struct{}) agent.Handler {
	return func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.LongRunning(agent.LongOperation{
			Kind: agent.OperationEventWait,
			Run: func(ctx context.Context, _ <-chan struct{}) (proto.Message, error) {
				entered <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			},
		}), nil
	}
}

var (
	capsTasks = map[string]any{"extensions": map[string]any{"io.modelcontextprotocol/tasks": map[string]any{}}}
	capsBoth  = map[string]any{
		"extensions":  map[string]any{"io.modelcontextprotocol/tasks": map[string]any{}},
		"elicitation": map[string]any{"form": map[string]any{}},
	}
)

func TestAgentAccessFirstEnableReturnsTheConnectionCommandOnce(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	initial := h.controller.Snapshot()
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF, initial.State)
	assert.False(t, initial.KeyPresent)
	assert.Equal(t, agentTestEndpoint, initial.Endpoint)

	first := h.enable(t)
	require.NotEmpty(t, first.ConnectionCommand)
	key := commandKey(t, first.ConnectionCommand)
	assert.Equal(t, `claude mcp add --transport http --scope user fallout-terminal `+agentTestEndpoint+
		` --header "Authorization: Bearer `+key+`"`, first.ConnectionCommand)
	assert.NotContains(t, first.ConnectionCommand, "mcp remove")
	assert.Equal(t, key, h.keys.stored(), "the shown key is the stored key")
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, first.Status.State)
	assert.True(t, first.Status.KeyPresent)
	saved := h.settings.current()
	assert.True(t, saved.EnabledPreference)
	assert.True(t, saved.KeyPresentHint)
	assert.Equal(t, []string{agentTestAddress}, h.listen.requested)

	status, body := h.client(t, key).call(t, "tools/list", nil, nil)
	require.Equal(t, http.StatusOK, status, "the verifier holds the stored key: %v", body)

	again := h.enable(t)
	assert.Empty(t, again.ConnectionCommand, "a running endpoint never shows the key again")
	disabled := h.controller.Disable(t.Context(), h.controller.Snapshot().Revision)
	require.True(t, disabled.OK)
	assert.Empty(t, disabled.ConnectionCommand)
	reenabled := h.enable(t)
	assert.Empty(t, reenabled.ConnectionCommand, "a stored key is never shown again")
	status, _ = h.client(t, key).call(t, "tools/list", nil, nil)
	assert.Equal(t, http.StatusOK, status, "re-enabling keeps the same key")

	for _, published := range h.publications() {
		assert.NotContains(t, fmt.Sprintf("%#v", published), key, "an event never carries the key")
	}
	assert.NotContains(t, fmt.Sprintf("%#v", h.controller.Snapshot()), key)
	assert.NotContains(t, h.accessLog.dump(), key, "a log record never carries the key")
	assert.NotContains(t, fmt.Sprintf("%#v", h.settings.current()), key)
	enabled := h.accessLog.events("agent.access.enabled")
	require.NotEmpty(t, enabled)
	assert.Equal(t, map[string]any{"category": "new_key", "source": "claude"}, enabled[0].fields)
}

func TestAgentAccessRestartWithThePreferenceOnRestoresTheSameKeyAndAddress(t *testing.T) {
	h := newAgentAccessHarness(t)
	key, err := mcp.GenerateKey()
	require.NoError(t, err)
	h.keys.key = []byte(key)
	h.settings.preferences = agentAccessPreferences{Version: 1, EnabledPreference: true, KeyPresentHint: true, Revision: 4}

	h.controller.Restore(t.Context())
	restored := h.controller.Snapshot()
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, restored.State)
	assert.Equal(t, agentTestEndpoint, restored.Endpoint)
	assert.True(t, restored.KeyPresent)
	assert.GreaterOrEqual(t, restored.Revision, uint64(4))
	assert.Equal(t, []string{agentTestAddress}, h.listen.requested, "the address never changes across restarts (FR-008)")
	status, _ := h.client(t, key).call(t, "tools/list", nil, nil)
	assert.Equal(t, http.StatusOK, status, "Claude Code reconnects with its configured key")
	assert.Equal(t, key, h.keys.stored(), "restoring never replaces the key")
	assert.Equal(t, map[string]any{"category": "restore", "source": "claude"}, h.accessLog.events("agent.access.enabled")[0].fields)
}

func TestAgentAccessStartupReconcilesTheKeyPresentHint(t *testing.T) {
	t.Run("key present but hint false", func(t *testing.T) {
		h := newAgentAccessHarness(t)
		h.keys.key = []byte("ftk_" + strings.Repeat("H", 43))
		h.settings.preferences = agentAccessPreferences{Version: 1, Revision: 2}
		h.controller.Restore(t.Context())
		assert.True(t, h.controller.Snapshot().KeyPresent)
		saved := h.settings.current()
		assert.True(t, saved.KeyPresentHint)
		assert.Greater(t, saved.Revision, uint64(2))
		assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF, h.controller.Snapshot().State)
		assert.Empty(t, h.listen.requested, "a disabled preference never binds")
	})
	// T128 (FR-001, US1/AC7): the panel says why the GM's «on» was not
	// honored instead of a plain «Выключен».
	t.Run("preference on but key missing", func(t *testing.T) {
		h := newAgentAccessHarness(t)
		h.settings.preferences = agentAccessPreferences{Version: 1, EnabledPreference: true, KeyPresentHint: true, Revision: 2}
		h.controller.Restore(t.Context())
		snapshot := h.controller.Snapshot()
		assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_FAILED, snapshot.State, "access stays off with its reason")
		native := routeAgentAccessSnapshot(snapshot)
		assert.Equal(t, "failed", native.State)
		assert.Equal(t, "key_missing", native.ErrorCategory)
		assert.False(t, snapshot.KeyPresent)
		published := h.publications()
		require.NotEmpty(t, published)
		assert.Equal(t, snapshot, published[len(published)-1], "the panel receives the reason")
		assert.Empty(t, h.listen.requested, "nothing binds without a key")
		saved := h.settings.current()
		assert.False(t, saved.EnabledPreference, "the next «Включить» creates a key and shows its command")
		assert.False(t, saved.KeyPresentHint)
		assert.Equal(t, []map[string]any{{"category": "key_missing", "source": "claude"}}, recordFields(h.accessLog.events("agent.access.disabled")))
		assert.Empty(t, h.accessLog.events("agent.access.listen_failed"), "nothing failed to listen")

		result := h.enable(t)
		assert.NotEmpty(t, result.ConnectionCommand)
		assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, result.Status.State)
		assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_UNSPECIFIED, result.Status.ErrorCategory)
	})
}

func TestAgentAccessDisableClosesStreamsWithdrawsConfirmationsAndClearsOperations(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.register(t, "wait_for_game_event", blockingWait(make(chan struct{}, 4)))
	h.register(t, "perform_live_action", func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.NeedConfirmation(agent.Confirmation{
			Headline: "Начать трансляцию",
			Guard:    agent.AuthoringGuard(0),
			Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
				return &agentv1.LiveActionResult{}, nil
			},
		}), nil
	})
	h.controller.Restore(t.Context())
	key := commandKey(t, h.enable(t).ConnectionCommand)
	client := h.client(t, key)

	stream := client.listen(t)
	connected := h.controller.Snapshot()
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_CONNECTED, connected.State)
	assert.Equal(t, 1, connected.OpenConnections)

	status, waitBody := client.call(t, "tools/call", map[string]any{"name": "wait_for_game_event", "arguments": map[string]any{}}, capsTasks)
	require.Equal(t, http.StatusOK, status, "%v", waitBody)
	waitTask, _ := resultField(waitBody, "taskId").(string)
	require.NotEmpty(t, waitTask)
	status, confirmBody := client.call(t, "tools/call", map[string]any{
		"name": "perform_live_action", "arguments": map[string]any{"startBroadcast": map[string]any{}},
	}, capsBoth)
	require.Equal(t, http.StatusOK, status, "%v", confirmBody)
	confirmTask, _ := resultField(confirmBody, "taskId").(string)
	require.NotEmpty(t, confirmTask)

	disabled := h.controller.Disable(t.Context(), h.controller.Snapshot().Revision)
	require.True(t, disabled.OK)
	stream.requireEnds(t)
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF, disabled.Status.State)
	require.Eventually(t, func() bool { return h.controller.Snapshot().OpenConnections == 0 }, 2*time.Second, 5*time.Millisecond)
	assert.False(t, h.settings.current().EnabledPreference)
	assert.Equal(t, key, h.keys.stored(), "disabling never deletes the key")

	withdrawn := false
	for _, record := range h.serviceLog.events("agent.confirmation") {
		withdrawn = withdrawn || record.fields["outcome"] == "withdrawn"
	}
	assert.True(t, withdrawn, "the waiting confirmation is withdrawn: %s", h.serviceLog.dump())
	for _, task := range []string{waitTask, confirmTask} {
		_, err := h.service.Operations().Get(task)
		require.ErrorIs(t, err, agent.ErrUnknownTask)
	}
	_, err := client.http.Do(client.request(t, t.Context(), "tools/list", nil, nil))
	require.Error(t, err, "nothing listens after «Выключить»")

	h.enable(t)
	reconnected := h.client(t, key)
	status, body := reconnected.call(t, "tasks/get", map[string]any{"taskId": waitTask}, capsTasks)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, float64(-32602), rpcErrorCode(body), "old task handles are unknown after re-enabling: %v", body)
	assert.Equal(t, map[string]any{"category": "gm", "source": "claude"}, h.accessLog.events("agent.access.disabled")[0].fields)
}

// TestAgentAccessStopAdmitsNothingOnceItWithdraws covers T120 (Constitution:
// Local Agent Access, FR-007): «Выключить», key replacement, and shutdown
// stop admitting requests before they withdraw confirmations and clear long
// operations. A request sent with the old key while the stop withdraws, the
// moment a waiting confirmation is withdrawn, must never be admitted, so no
// confirmation it would create can outlive the stop.
func TestAgentAccessStopAdmitsNothingOnceItWithdraws(t *testing.T) {
	stops := map[string]func(*agentAccessHarness, *testing.T){
		"disable": func(h *agentAccessHarness, t *testing.T) {
			require.True(t, h.controller.Disable(t.Context(), h.controller.Snapshot().Revision).OK)
		},
		"key replacement": func(h *agentAccessHarness, t *testing.T) {
			require.True(t, h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision).OK)
		},
		"shutdown": func(h *agentAccessHarness, t *testing.T) {
			require.NoError(t, h.controller.Shutdown(t.Context()))
		},
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			h := newAgentAccessHarness(t)
			var applied atomic.Int32
			h.register(t, "perform_live_action", func(context.Context, *agent.Call) (agent.Reply, error) {
				return agent.NeedConfirmation(agent.Confirmation{
					Headline: "Начать трансляцию",
					Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
						applied.Add(1)
						return &agentv1.LiveActionResult{}, nil
					},
				}), nil
			})
			h.controller.Restore(t.Context())
			key := commandKey(t, h.enable(t).ConnectionCommand)
			client := h.client(t, key)
			arguments := map[string]any{"name": "perform_live_action", "arguments": map[string]any{"startBroadcast": map[string]any{}}}
			status, body := client.call(t, "tools/call", arguments, capsBoth)
			require.Equal(t, http.StatusOK, status, "%v", body)
			require.Equal(t, "task", resultField(body, "resultType"), "a confirmation waits for the stop to withdraw")

			// The probe asks on the same request (MRTR), whose confirmation has
			// no task, so only the admission check can keep it out.
			capsDialog := map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
			var (
				once        sync.Once
				probeErr    error
				probeStatus int
				probeBody   map[string]any
			)
			h.serviceLog.setObserver(func(record agentTestRecord) {
				if record.event != "agent.confirmation" || record.fields["outcome"] != "withdrawn" {
					return
				}
				once.Do(func() {
					ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Second)
					defer cancel()
					resp, err := client.http.Do(client.request(t, ctx, "tools/call", arguments, capsDialog))
					if err != nil {
						probeErr = err
						return
					}
					defer func() { _ = resp.Body.Close() }()
					probeStatus = resp.StatusCode
					raw, _ := io.ReadAll(resp.Body)
					_ = json.Unmarshal(raw, &probeBody)
				})
			})

			stop(h, t)

			h.serviceLog.setObserver(nil)
			require.True(t, probeErr != nil || probeStatus != 0, "the stop withdrew the waiting confirmation")
			if probeErr == nil {
				assert.Equal(t, http.StatusUnauthorized, probeStatus,
					"a request during the stop is refused, never admitted: %v", probeBody)
				assert.Nil(t, resultField(probeBody, "requestState"), "no confirmation is created during the stop")
			}
			assert.Zero(t, applied.Load())
		})
	}
}

// TestAgentAccessStopMakesEveryEarlierConfirmationUnknown covers FR-007:
// after «Выключить» and «Включить», or after «Новый ключ», a confirmation
// from before the stop is unknown on every path. Its MRTR retry, its dialog
// task, and its Overseer card are refused as unknown rather than answered
// with the stored WITHDRAWN outcome, which is still recorded at the stop.
func TestAgentAccessStopMakesEveryEarlierConfirmationUnknown(t *testing.T) {
	stops := map[string]func(*agentAccessHarness, *testing.T, string) string{
		"disable and enable": func(h *agentAccessHarness, t *testing.T, key string) string {
			require.True(t, h.controller.Disable(t.Context(), h.controller.Snapshot().Revision).OK)
			h.enable(t)
			return key
		},
		"key replacement": func(h *agentAccessHarness, t *testing.T, _ string) string {
			replaced := h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision)
			require.True(t, replaced.OK, "replace: %v", replaced.ErrorCategory)
			return commandKey(t, replaced.ConnectionCommand)
		},
	}
	for name, stop := range stops {
		t.Run(name, func(t *testing.T) {
			events := &recordingConfirmationEvents{}
			sink := &agentCardSink{}
			h := newAgentAccessHarness(t, withAgentCards(sink))
			sink.bind(events.publish, h.controller.setWaitingConfirmations)
			var applied atomic.Int32
			h.register(t, "perform_live_action", func(context.Context, *agent.Call) (agent.Reply, error) {
				return agent.NeedConfirmation(agent.Confirmation{
					Headline: "Начать трансляцию",
					Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
						applied.Add(1)
						return &agentv1.LiveActionResult{}, nil
					},
				}), nil
			})
			h.controller.Restore(t.Context())
			client := h.client(t, commandKey(t, h.enable(t).ConnectionCommand))
			call := map[string]any{"name": "perform_live_action", "arguments": map[string]any{"startBroadcast": map[string]any{}}}
			capsDialog := map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}

			status, mrtr := client.call(t, "tools/call", call, capsDialog)
			require.Equal(t, http.StatusOK, status, "%v", mrtr)
			requestState, _ := resultField(mrtr, "requestState").(string)
			require.NotEmpty(t, requestState, "the dialog asks on the same request: %v", mrtr)
			mrtrRequests, _ := resultField(mrtr, "inputRequests").(map[string]any)
			require.Len(t, mrtrRequests, 1)

			status, dialog := client.call(t, "tools/call", call, capsBoth)
			require.Equal(t, http.StatusOK, status, "%v", dialog)
			dialogTask, _ := resultField(dialog, "taskId").(string)
			require.NotEmpty(t, dialogTask, "%v", dialog)
			status, waiting := client.call(t, "tasks/get", map[string]any{"taskId": dialogTask}, capsTasks)
			require.Equal(t, http.StatusOK, status, "%v", waiting)
			dialogRequests, _ := resultField(waiting, "inputRequests").(map[string]any)
			require.Len(t, dialogRequests, 1)

			status, card := client.call(t, "tools/call", call, capsTasks)
			require.Equal(t, http.StatusOK, status, "%v", card)
			cardTask, _ := resultField(card, "taskId").(string)
			require.NotEmpty(t, cardTask, "%v", card)
			published := events.all()
			require.NotEmpty(t, published)
			cards := published[len(published)-1].Cards
			require.Len(t, cards, 1)
			cardID := cards[0].ConfirmationID

			client = h.client(t, stop(h, t, client.key))

			var outcomes []any
			for _, record := range h.serviceLog.events("agent.confirmation") {
				outcomes = append(outcomes, record.fields["outcome"])
			}
			assert.Equal(t, []any{"withdrawn", "withdrawn", "withdrawn"}, outcomes,
				"the stop still records every withdrawn confirmation: %s", h.serviceLog.dump())

			confirm := map[string]any{"action": "accept", "content": map[string]any{"decision": "confirm"}}
			retry := maps.Clone(call)
			retry["requestState"] = requestState
			retry["inputResponses"] = map[string]any{slices.Collect(maps.Keys(mrtrRequests))[0]: confirm}
			status, body := client.call(t, "tools/call", retry, capsDialog)
			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, float64(-32602), rpcErrorCode(body), "an MRTR retry from before the stop is unknown: %v", body)

			status, body = client.call(t, "tasks/get", map[string]any{"taskId": dialogTask}, capsTasks)
			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, float64(-32602), rpcErrorCode(body), "a dialog task from before the stop is unknown: %v", body)
			status, body = client.call(t, "tasks/update", map[string]any{
				"taskId":         dialogTask,
				"inputResponses": map[string]any{slices.Collect(maps.Keys(dialogRequests))[0]: confirm},
			}, capsBoth)
			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, float64(-32602), rpcErrorCode(body), "a dialog answer from before the stop is unknown: %v", body)

			outcome, ok := h.service.DecideConfirmation(t.Context(), cardID, agent.DecisionConfirm)
			assert.False(t, ok)
			assert.Equal(t, agentv1.ConfirmationOutcome_CONFIRMATION_OUTCOME_UNSPECIFIED, outcome,
				"a card from before the stop has no stored outcome")
			status, body = client.call(t, "tasks/get", map[string]any{"taskId": cardTask}, capsTasks)
			assert.Equal(t, http.StatusOK, status)
			assert.Equal(t, float64(-32602), rpcErrorCode(body), "a card task from before the stop is unknown: %v", body)

			assert.Zero(t, applied.Load())
		})
	}
}

func TestAgentAccessReplaceKeyRefusesTheOldKeyAtOnce(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	oldKey := commandKey(t, h.enable(t).ConnectionCommand)
	stream := h.client(t, oldKey).listen(t)

	replaced := h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision)
	require.True(t, replaced.OK, "replace: %v", replaced.ErrorCategory)
	newKey := commandKey(t, replaced.ConnectionCommand)
	assert.NotEqual(t, oldKey, newKey)
	assert.Equal(t, "claude mcp remove --scope user fallout-terminal\n"+
		`claude mcp add --transport http --scope user fallout-terminal `+agentTestEndpoint+
		` --header "Authorization: Bearer `+newKey+`"`, replaced.ConnectionCommand)
	assert.Equal(t, newKey, h.keys.stored())
	stream.requireEnds(t)

	status, _ := h.client(t, oldKey).call(t, "tools/list", nil, nil)
	assert.Equal(t, http.StatusUnauthorized, status, "the old key stops working at once (FR-006)")
	status, _ = h.client(t, newKey).call(t, "tools/list", nil, nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, h.controller.Snapshot().State)
	for _, published := range h.publications() {
		assert.NotContains(t, fmt.Sprintf("%#v", published), newKey)
	}
	assert.NotContains(t, h.accessLog.dump(), newKey)
	assert.Len(t, h.accessLog.events("agent.access.key_replaced"), 1)
}

func TestAgentAccessFailedKeyReplacementKeepsTheOldKey(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	oldKey := commandKey(t, h.enable(t).ConnectionCommand)
	h.keys.replaceErr = tunnelservice.ErrSecretStoreLocked

	result := h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision)
	assert.False(t, result.OK)
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED, result.ErrorCategory)
	assert.Empty(t, result.ConnectionCommand)
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, result.Status.State, "access stays on with the old key")
	status, _ := h.client(t, oldKey).call(t, "tools/list", nil, nil)
	assert.Equal(t, http.StatusOK, status)
	records := h.accessLog.events("agent.access.key_replaced")
	require.Len(t, records, 1)
	assert.Equal(t, map[string]any{"category": "secret_store_locked", "source": "claude"}, records[0].fields)
	assert.Empty(t, h.accessLog.events("agent.access.listen_failed"))
}

func TestAgentAccessFailuresLeaveAccessOffWithTheirCategory(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(*agentAccessHarness)
		want    agentaccessv1.AgentAccessErrorCategory
	}{
		{
			name:    "locked store",
			prepare: func(h *agentAccessHarness) { h.keys.presenceErr = tunnelservice.ErrSecretStoreLocked },
			want:    agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED,
		},
		{
			name:    "denied store",
			prepare: func(h *agentAccessHarness) { h.keys.replaceErr = tunnelservice.ErrSecretStoreDenied },
			want:    agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED,
		},
		{
			name:    "cancelled prompt",
			prepare: func(h *agentAccessHarness) { h.keys.replaceErr = tunnelservice.ErrSecretStoreUserCancelled },
			want:    agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED,
		},
		{
			name:    "unavailable store",
			prepare: func(h *agentAccessHarness) { h.keys.readErr = tunnelservice.ErrSecretStoreUnavailable },
			want:    agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_UNAVAILABLE,
		},
		{
			name: "address in use",
			prepare: func(h *agentAccessHarness) {
				h.listen.err = errors.New("listen tcp 127.0.0.1:3691: bind: address already in use")
			},
			want: agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newAgentAccessHarness(t)
			h.controller.Restore(t.Context())
			test.prepare(h)

			result := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
			assert.False(t, result.OK)
			assert.Equal(t, test.want, result.ErrorCategory)
			assert.Empty(t, result.ConnectionCommand, "a failed enable shows no key")
			assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_FAILED, result.Status.State)
			assert.Equal(t, test.want, result.Status.ErrorCategory)
			assert.Equal(t, result.Status, h.controller.Snapshot())
			assert.Empty(t, h.keys.stored(), "no key is left behind whose command was never shown")
			failures := h.accessLog.events("agent.access.listen_failed")
			require.Len(t, failures, 1)
			assert.Equal(t, test.want, agentAccessCategoryFromLog(t, failures[0]))
		})
	}
}

// T156 (contracts/mcp-endpoint.md § Logging, docs/runtime-logs.md): every
// agent.access.* record carries source: claude, like the agent service's
// records.
func TestAgentAccessRecordsCarryTheClaudeSource(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	h.enable(t)
	require.True(t, h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision).OK)
	require.True(t, h.controller.Disable(t.Context(), h.controller.Snapshot().Revision).OK)
	h.listen.err = errors.New("listen tcp 127.0.0.1:3691: bind: address already in use")
	require.False(t, h.controller.Enable(t.Context(), h.controller.Snapshot().Revision).OK)

	for _, event := range []string{
		recordAgentAccessEnabled, recordAgentAccessDisabled, recordAgentAccessKeyReplaced, recordAgentAccessListenFailed,
	} {
		records := h.accessLog.events(event)
		require.NotEmpty(t, records, event)
		for _, record := range records {
			assert.Equal(t, "claude", record.fields["source"], "%s %v", event, record.fields)
		}
	}
}

// T140, T153 (FR-008, FR-001): a first «Включить» that fails leaves no key,
// or cannot read whether one is stored while none is known to exist, so it
// must not leave the preference on either: a restart that finds no key would
// then report KEY_MISSING instead of the failure the GM saw. With a stored
// key the preference stays on, and a restart retries and reports the real
// cause or starts with that key.
func TestAgentAccessFailedFirstEnableNeverRestartsAsKeyMissing(t *testing.T) {
	addressInUse := errors.New("listen tcp 127.0.0.1:3691: bind: address already in use")
	for _, test := range []struct {
		name string
		// fail makes the first «Включить» fail; heal undoes it.
		fail, heal func(*agentAccessHarness)
		want       agentaccessv1.AgentAccessErrorCategory
	}{
		{
			name: "address in use",
			fail: func(h *agentAccessHarness) { h.listen.err = addressInUse },
			heal: func(h *agentAccessHarness) { h.listen.err = nil },
			want: agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE,
		},
		{
			name: "new key unreadable",
			fail: func(h *agentAccessHarness) { h.keys.readErr = tunnelservice.ErrSecretStoreUnavailable },
			heal: func(h *agentAccessHarness) { h.keys.readErr = nil },
			want: agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_UNAVAILABLE,
		},
		{
			name: "new key refused",
			fail: func(h *agentAccessHarness) { h.keys.replaceErr = tunnelservice.ErrSecretStoreDenied },
			heal: func(h *agentAccessHarness) { h.keys.replaceErr = nil },
			want: agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED,
		},
		{
			name: "key presence unreadable",
			fail: func(h *agentAccessHarness) { h.keys.presenceErr = tunnelservice.ErrSecretStoreLocked },
			heal: func(h *agentAccessHarness) { h.keys.presenceErr = nil },
			want: agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newAgentAccessHarness(t)
			h.controller.Restore(t.Context())
			test.fail(h)

			failed := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
			require.False(t, failed.OK)
			assert.Equal(t, test.want, failed.ErrorCategory)
			assert.Empty(t, h.keys.stored(), "no key is left whose command was never shown")
			assert.False(t, h.settings.current().EnabledPreference, "without a key a restart cannot honor «on»")

			// The cause is gone by the restart, which then reads the store and
			// finds no key.
			test.heal(h)
			restarted := newAgentAccessHarness(t, withAgentStoresOf(h))
			requested := len(h.listen.requested)
			restarted.controller.Restore(t.Context())
			snapshot := restarted.controller.Snapshot()
			assert.NotEqual(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_KEY_MISSING, snapshot.ErrorCategory)
			assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF, snapshot.State)
			assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_UNSPECIFIED, snapshot.ErrorCategory)
			assert.Len(t, h.listen.requested, requested, "access left off never binds at startup")

			enabled := restarted.enable(t)
			assert.NotEmpty(t, enabled.ConnectionCommand, "«Включить» creates a key and shows its command")
			assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, enabled.Status.State)
		})
	}

	t.Run("a stored key keeps the preference on", func(t *testing.T) {
		h := newAgentAccessHarness(t)
		h.controller.Restore(t.Context())
		h.enable(t)
		require.True(t, h.controller.Disable(t.Context(), h.controller.Snapshot().Revision).OK)
		h.listen.err = addressInUse

		failed := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
		require.False(t, failed.OK)
		assert.NotEmpty(t, h.keys.stored(), "the configured client's key stays")
		assert.True(t, h.settings.current().EnabledPreference, "a restart tries again with the stored key")

		restarted := newAgentAccessHarness(t, withAgentStoresOf(h))
		restarted.controller.Restore(t.Context())
		snapshot := restarted.controller.Snapshot()
		assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_FAILED, snapshot.State)
		assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE, snapshot.ErrorCategory,
			"the panel says the address is busy (FR-008)")
	})

	t.Run("a known key keeps the preference on when its presence is unreadable", func(t *testing.T) {
		h := newAgentAccessHarness(t)
		h.controller.Restore(t.Context())
		h.enable(t)
		require.True(t, h.controller.Disable(t.Context(), h.controller.Snapshot().Revision).OK)
		h.keys.presenceErr = tunnelservice.ErrSecretStoreLocked

		failed := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
		require.False(t, failed.OK)
		assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_LOCKED, failed.ErrorCategory)
		assert.Empty(t, failed.ConnectionCommand)
		assert.True(t, h.settings.current().EnabledPreference, "a restart tries again with the stored key")

		h.keys.presenceErr = nil
		restarted := newAgentAccessHarness(t, withAgentStoresOf(h))
		restarted.controller.Restore(t.Context())
		snapshot := restarted.controller.Snapshot()
		assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, snapshot.State, "the restart starts with the stored key")
		assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_UNSPECIFIED, snapshot.ErrorCategory)
	})
}

// T146 (FR-005): a first «Включить» that stored a new key and then failed
// deletes the key, because its command was never shown. When the secure
// store refuses the deletion, the key stays stored, so the result shows its
// connection command once, as after «Новый ключ», and the preference stays
// on, as with any stored key: no stored key is one whose command was never
// shown, and a later «Включить» or restart uses the key the GM was given.
func TestAgentAccessFirstEnableNeverKeepsAKeyWithoutItsCommand(t *testing.T) {
	addressInUse := errors.New("listen tcp 127.0.0.1:3691: bind: address already in use")
	for _, test := range []struct {
		name       string
		fail, heal func(*agentAccessHarness)
		deleteErr  error
		want       agentaccessv1.AgentAccessErrorCategory
	}{
		{
			name: "address in use, store locked",
			fail: func(h *agentAccessHarness) { h.listen.err = addressInUse },
			heal: func(h *agentAccessHarness) { h.listen.err = nil },
			// Locked again before the deletion.
			deleteErr: tunnelservice.ErrSecretStoreLocked,
			want:      agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE,
		},
		{
			name:      "new key unreadable, deletion denied",
			fail:      func(h *agentAccessHarness) { h.keys.readErr = tunnelservice.ErrSecretStoreDenied },
			heal:      func(h *agentAccessHarness) { h.keys.readErr = nil },
			deleteErr: tunnelservice.ErrSecretStoreDenied,
			want:      agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_SECRET_STORE_DENIED,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newAgentAccessHarness(t)
			h.controller.Restore(t.Context())
			test.fail(h)
			h.keys.deleteErr = test.deleteErr

			failed := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)

			require.False(t, failed.OK)
			assert.Equal(t, test.want, failed.ErrorCategory)
			assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_FAILED, failed.Status.State)
			require.NotEmpty(t, h.keys.stored(), "the store refused the deletion")
			require.NotEmpty(t, failed.ConnectionCommand, "the stored key's command is shown")
			assert.Equal(t, h.keys.stored(), commandKey(t, failed.ConnectionCommand))
			assert.NotContains(t, failed.ConnectionCommand, "claude mcp remove", "nothing was registered before")
			assert.True(t, failed.Status.KeyPresent)
			assert.True(t, h.settings.current().EnabledPreference, "a restart tries again with the shown key")
			assert.Len(t, h.accessLog.events("agent.access.listen_failed"), 1)
			assert.NotContains(t, h.accessLog.dump(), h.keys.stored(), "the key is never logged")

			test.heal(h)
			again := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
			require.True(t, again.OK, "enable: %v", again.ErrorCategory)
			assert.Empty(t, again.ConnectionCommand, "the key's command was shown once already")
			assert.Equal(t, commandKey(t, failed.ConnectionCommand), h.keys.stored())
		})
	}

	t.Run("a cancelled command still deletes its key", func(t *testing.T) {
		h := newAgentAccessHarness(t)
		h.controller.Restore(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		h.listen.err = addressInUse
		h.listen.called = cancel

		failed := h.controller.Enable(ctx, h.controller.Snapshot().Revision)

		require.False(t, failed.OK)
		assert.Empty(t, h.keys.stored(), "the deletion outlives the command")
		assert.Empty(t, failed.ConnectionCommand)
		assert.False(t, failed.Status.KeyPresent)
		assert.False(t, h.settings.current().EnabledPreference)
	})
}

// T146: a first «Включить» that fails and cannot save the preference off
// again leaves «on» stored with no key. The failure is not ignored: the
// result reports it as INTERNAL, which a preference that cannot be saved
// would also give the next «Включить», and the cause it ended for is
// recorded.
func TestAgentAccessFailedFirstEnableReportsAPreferenceItCannotSaveOff(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	h.listen.err = errors.New("listen tcp 127.0.0.1:3691: bind: address already in use")
	h.settings.refuse = func(preferences agentAccessPreferences) error {
		if !preferences.EnabledPreference {
			return errors.New("disk full")
		}
		return nil
	}

	failed := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)

	require.False(t, failed.OK)
	assert.Empty(t, h.keys.stored(), "the unshown key is deleted")
	assert.Empty(t, failed.ConnectionCommand)
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_INTERNAL, failed.ErrorCategory)
	assert.Equal(t, failed.ErrorCategory, failed.Status.ErrorCategory)
	failures := h.accessLog.events("agent.access.listen_failed")
	require.Len(t, failures, 2)
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_ADDRESS_IN_USE, agentAccessCategoryFromLog(t, failures[0]))
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_INTERNAL, agentAccessCategoryFromLog(t, failures[1]))
	assert.True(t, h.settings.current().EnabledPreference, "the preference could not be saved off")
}

func agentAccessCategoryFromLog(t *testing.T, record agentTestRecord) agentaccessv1.AgentAccessErrorCategory {
	t.Helper()
	category, ok := record.fields["category"].(string)
	require.True(t, ok)
	value, ok := agentaccessv1.AgentAccessErrorCategory_value["AGENT_ACCESS_ERROR_CATEGORY_"+strings.ToUpper(category)]
	require.True(t, ok, "unknown category %q", category)
	return agentaccessv1.AgentAccessErrorCategory(value)
}

func TestAgentAccessStaleExpectedRevisionGivesConflict(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	before := h.controller.Snapshot().Revision
	key := commandKey(t, h.enable(t).ConnectionCommand)
	afterEnable := h.controller.Snapshot().Revision

	stale := h.controller.Disable(t.Context(), before)
	assert.False(t, stale.OK)
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_CONFLICT, stale.ErrorCategory)
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_WAITING, h.controller.Snapshot().State, "a refused command changes nothing")
	future := h.controller.ReplaceKey(t.Context(), h.controller.Snapshot().Revision+10)
	assert.Equal(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_CONFLICT, future.ErrorCategory)
	assert.Empty(t, future.ConnectionCommand)
	assert.Equal(t, key, h.keys.stored())

	h.client(t, key).listen(t)
	assert.Greater(t, h.controller.Snapshot().Revision, afterEnable, "a connection advances the snapshot revision")
	current := h.controller.Disable(t.Context(), afterEnable)
	assert.True(t, current.OK, "a connection change alone never makes a command stale")
}

func TestAgentAccessShutdownWithAnOpenStreamAndARunningTaskEndsWithinTwoSeconds(t *testing.T) {
	h := newAgentAccessHarness(t)
	entered := make(chan struct{}, 4)
	h.register(t, "wait_for_game_event", blockingWait(entered))
	h.controller.Restore(t.Context())
	key := commandKey(t, h.enable(t).ConnectionCommand)
	client := h.client(t, key)
	stream := client.listen(t)
	status, body := client.call(t, "tools/call", map[string]any{"name": "wait_for_game_event", "arguments": map[string]any{}}, capsTasks)
	require.Equal(t, http.StatusOK, status)
	task, _ := resultField(body, "taskId").(string)
	require.NotEmpty(t, task)
	synchronous := make(chan struct{})
	go func() {
		defer close(synchronous)
		resp, err := client.http.Do(client.request(t, context.WithoutCancel(t.Context()), "tools/call",
			map[string]any{"name": "wait_for_game_event", "arguments": map[string]any{}}, nil))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}()
	for range 2 { // the task and the synchronous wait are both running
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("a wait did not start")
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	published := len(h.publications())
	started := time.Now()
	require.NoError(t, h.controller.Shutdown(ctx))
	assert.Less(t, time.Since(started), 2*time.Second, "shutdown stays within the agent's 2 s share")
	stream.requireEnds(t)
	select {
	case <-synchronous:
	case <-time.After(2 * time.Second):
		t.Fatal("the synchronous wait outlived shutdown")
	}
	_, err := h.service.Operations().Get(task)
	require.ErrorIs(t, err, agent.ErrUnknownTask)
	assert.Equal(t, int32(1), h.stopped.Load(), "state delivery stops at shutdown")
	assert.True(t, h.settings.current().EnabledPreference, "shutdown keeps the GM's choice for the next start")
	assert.Len(t, h.publications(), published, "nothing is published once shutdown begins")

	refused := h.controller.Enable(t.Context(), h.controller.Snapshot().Revision)
	assert.False(t, refused.OK)
	require.NoError(t, h.controller.Shutdown(ctx), "shutdown is idempotent")
	assert.Equal(t, int32(1), h.stopped.Load())
}

// blockingAgentKeyStore is a fakeAgentKeyStore whose next call of the held
// method waits until release whatever its context says, as an operating
// system's secure store waits on its prompt.
type blockingAgentKeyStore struct {
	*fakeAgentKeyStore
	gate    sync.Mutex
	held    string
	entered chan struct{}
	release chan struct{}
}

func newBlockingAgentKeyStore() *blockingAgentKeyStore {
	return &blockingAgentKeyStore{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

// hold makes the next call of method wait.
func (s *blockingAgentKeyStore) hold(method string) {
	s.gate.Lock()
	defer s.gate.Unlock()
	s.held = method
}

func (s *blockingAgentKeyStore) wait(method string) {
	s.gate.Lock()
	held := s.held == method
	if held {
		s.held = ""
	}
	s.gate.Unlock()
	if held {
		s.entered <- struct{}{}
		<-s.release
	}
}

func (s *blockingAgentKeyStore) Presence(ctx context.Context) (bool, error) {
	s.wait("Presence")
	return s.fakeAgentKeyStore.Presence(ctx)
}

func (s *blockingAgentKeyStore) Replace(ctx context.Context, key []byte) error {
	s.wait("Replace")
	return s.fakeAgentKeyStore.Replace(ctx, key)
}

func (s *blockingAgentKeyStore) WithKey(ctx context.Context, use func([]byte) error) error {
	s.wait("WithKey")
	return s.fakeAgentKeyStore.WithKey(ctx, use)
}

// listening reports whether the controller holds a running listener.
func (h *agentAccessHarness) listening() bool {
	h.controller.mu.Lock()
	defer h.controller.mu.Unlock()
	return h.controller.listener != nil
}

// TestAgentAccessShutdownEndsWithinItsBudgetWhileTheSecureStoreWaits covers
// FR-007: a command or the startup restore can wait on the operating
// system's secure-store prompt while it holds the controller, yet quitting
// stops the endpoint within the agent's 2 s share, and the command, once
// the prompt is answered, leaves no listener running.
func TestAgentAccessShutdownEndsWithinItsBudgetWhileTheSecureStoreWaits(t *testing.T) {
	tests := map[string]struct {
		// method is the secure-store call that waits.
		method string
		// prepare readies the controller before the call waits.
		prepare func(t *testing.T, h *agentAccessHarness)
		// run is the command that waits.
		run func(ctx context.Context, h *agentAccessHarness)
	}{
		"a first «Включить» asking whether a key exists": {
			method:  "Presence",
			prepare: func(t *testing.T, h *agentAccessHarness) { h.controller.Restore(t.Context()) },
			run: func(ctx context.Context, h *agentAccessHarness) {
				h.controller.Enable(ctx, h.controller.Snapshot().Revision)
			},
		},
		"«Новый ключ» while access is on": {
			method: "Replace",
			prepare: func(t *testing.T, h *agentAccessHarness) {
				h.controller.Restore(t.Context())
				h.enable(t)
				require.True(t, h.listening())
			},
			run: func(ctx context.Context, h *agentAccessHarness) {
				h.controller.ReplaceKey(ctx, h.controller.Snapshot().Revision)
			},
		},
		"the startup restore reading the key": {
			method: "WithKey",
			prepare: func(t *testing.T, h *agentAccessHarness) {
				key, err := mcp.GenerateKey()
				require.NoError(t, err)
				require.NoError(t, h.keys.Replace(t.Context(), []byte(key)))
				require.NoError(t, h.settings.Save(agentAccessPreferences{
					Version: agentAccessSettingsVersion, EnabledPreference: true, KeyPresentHint: true, Revision: 1,
				}))
			},
			run: func(ctx context.Context, h *agentAccessHarness) { h.controller.Restore(ctx) },
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			keys := newBlockingAgentKeyStore()
			release := sync.OnceFunc(func() { close(keys.release) })
			h := newAgentAccessHarness(t, withAgentBlockingKeys(keys))
			t.Cleanup(release)
			tt.prepare(t, h)
			keys.hold(tt.method)
			ran := make(chan struct{})
			go func() {
				defer close(ran)
				tt.run(context.WithoutCancel(t.Context()), h)
			}()
			awaitSignalForAppTest(t, keys.entered, "the secure-store prompt")

			ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			t.Cleanup(cancel)
			started := time.Now()
			stopped := make(chan error, 1)
			go func() { stopped <- h.controller.Shutdown(ctx) }()
			var err error
			returned := false
			select {
			case err = <-stopped:
				returned = true
			case <-time.After(agentStopBudget + time.Second):
			}
			require.True(t, returned, "Shutdown waited on the secure-store prompt")
			require.NoError(t, err)
			assert.Less(t, time.Since(started), agentStopBudget, "shutdown stays within the agent's 2 s share")
			assert.False(t, h.listening(), "shutdown stops the endpoint")
			assert.Equal(t, int32(1), h.stopped.Load(), "state delivery stops at shutdown")

			release()
			awaitSignalForAppTest(t, ran, "the command after the prompt")
			assert.False(t, h.listening(), "the command leaves no listener running after shutdown")
			if bound := h.listen.boundAddress(); bound != "" {
				connection, dialErr := net.DialTimeout("tcp", bound, time.Second)
				if dialErr == nil {
					_ = connection.Close()
				}
				assert.Error(t, dialErr, "nothing accepts connections on %s", bound)
			}
		})
	}
}

// TestAgentAccessRestoreCutShortByQuittingEndsQuietly covers FR-060 and
// FR-009: quitting ends the startup restore's context and then closes access,
// and a restore whose secure-store call returns in between, or after, is not
// a failure. It publishes no FAILED status and writes no
// agent.access.listen_failed record that would blame the secure store, and it
// starts no listener.
// TestAgentAccessRestoreOfAnOffPreferencePublishesWhenThePresenceIsUnreadable
// covers FR-001 and FR-009: a restore of access left off whose secure store
// cannot answer still publishes the stored revision and key hint, so the
// panel shows «Новый ключ» and the GM's first «Включить» is not CONFLICT.
func TestAgentAccessRestoreOfAnOffPreferencePublishesWhenThePresenceIsUnreadable(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.settings.preferences = agentAccessPreferences{
		Version: agentAccessSettingsVersion, EnabledPreference: false, KeyPresentHint: true, Revision: 5,
	}
	h.keys.presenceErr = tunnelservice.ErrSecretStoreLocked

	h.controller.Restore(t.Context())

	published := h.publications()
	require.NotEmpty(t, published, "the restore publishes the stored state")
	last := published[len(published)-1]
	assert.GreaterOrEqual(t, last.Revision, uint64(5), "the panel holds the stored revision")
	assert.True(t, last.KeyPresent, "the panel shows «Новый ключ» for the stored key")
	assert.Equal(t, agentaccessv1.AgentAccessState_AGENT_ACCESS_STATE_OFF, last.State, "access stays off")

	result := h.controller.Enable(t.Context(), last.Revision)
	assert.NotEqual(t, agentaccessv1.AgentAccessErrorCategory_AGENT_ACCESS_ERROR_CATEGORY_CONFLICT, result.ErrorCategory,
		"the GM's first «Включить» at the published revision is not refused as stale")
}

func TestAgentAccessRestoreCutShortByQuittingEndsQuietly(t *testing.T) {
	quits := map[string]func(t *testing.T, h *agentAccessHarness, cancel context.CancelFunc){
		// App.Shutdown ends the restore's context first; the store answers
		// before access is closed.
		"the context ends before access closes": func(_ *testing.T, _ *agentAccessHarness, cancel context.CancelFunc) {
			cancel()
		},
		"access closes": func(t *testing.T, h *agentAccessHarness, cancel context.CancelFunc) {
			cancel()
			ctx, stop := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
			t.Cleanup(stop)
			require.NoError(t, h.controller.Shutdown(ctx))
		},
	}
	for _, method := range []string{"Presence", "WithKey"} {
		for name, quit := range quits {
			t.Run(method+" while "+name, func(t *testing.T) {
				keys := newBlockingAgentKeyStore()
				release := sync.OnceFunc(func() { close(keys.release) })
				h := newAgentAccessHarness(t, withAgentBlockingKeys(keys))
				t.Cleanup(release)
				key, err := mcp.GenerateKey()
				require.NoError(t, err)
				require.NoError(t, h.keys.Replace(t.Context(), []byte(key)))
				require.NoError(t, h.settings.Save(agentAccessPreferences{
					Version: agentAccessSettingsVersion, EnabledPreference: true, KeyPresentHint: true, Revision: 1,
				}))
				keys.hold(method)
				ctx, cancel := context.WithCancel(t.Context())
				t.Cleanup(cancel)
				restored := make(chan struct{})
				go func() {
					defer close(restored)
					h.controller.Restore(ctx)
				}()
				awaitSignalForAppTest(t, keys.entered, "the secure-store prompt of the restore")

				quit(t, h, cancel)
				release()
				awaitSignalForAppTest(t, restored, "the restore once the prompt is answered")

				assert.Empty(t, h.failedPublications(), "a restore cut short publishes no failure")
				assert.Empty(t, h.accessLog.events(recordAgentAccessListenFailed), "a restore cut short records no failure")
				assert.NotEqual(t, agentAccessFailed, h.controller.Snapshot().State)
				assert.False(t, h.listening(), "a restore cut short starts no listener")
				assert.True(t, h.settings.current().EnabledPreference, "the GM's «on» is kept for the next start")
			})
		}
	}
}

// TestAgentAccessPublishesNothingOnceShutdownReturns covers FR-060: a status
// publication already on its way when quitting begins is delivered before
// Shutdown closes access, never after it returned.
func TestAgentAccessPublishesNothingOnceShutdownReturns(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	h.enable(t)
	entered, release := h.holdNextPublication(t)
	published := make(chan struct{})
	go func() {
		defer close(published)
		h.controller.setWaitingConfirmations(1)
	}()
	awaitSignalForAppTest(t, entered, "the publication")

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	t.Cleanup(cancel)
	stopped := make(chan struct{})
	var atReturn int
	go func() {
		defer close(stopped)
		assert.NoError(t, h.controller.Shutdown(ctx))
		atReturn = len(h.publications())
	}()
	select {
	case <-stopped:
	case <-time.After(200 * time.Millisecond):
	}
	release()
	awaitSignalForAppTest(t, published, "the publication")
	awaitSignalForAppTest(t, stopped, "shutdown")

	assert.Len(t, h.publications(), atReturn, "nothing is published once Shutdown returned")
	assert.False(t, h.listening())
}

// TestAgentAccessRestoreAfterAGMCommandChangesNothing covers FR-009: the
// startup restore runs on its own goroutine, so the GM's «Включить» or
// «Выключить» can come first. The GM's choice is then newer than the stored
// one: the restore leaves access as the command left it, rather than binding
// the address again and reporting its own listener as ADDRESS_IN_USE.
func TestAgentAccessRestoreAfterAGMCommandChangesNothing(t *testing.T) {
	tests := map[string]struct {
		command func(t *testing.T, h *agentAccessHarness)
		running bool
	}{
		"«Включить»": {command: func(t *testing.T, h *agentAccessHarness) { h.enable(t) }, running: true},
		"«Включить» and «Выключить»": {command: func(t *testing.T, h *agentAccessHarness) {
			h.enable(t)
			disabled := h.controller.Disable(t.Context(), h.controller.Snapshot().Revision)
			require.True(t, disabled.OK, "disable: %v", disabled.ErrorCategory)
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newAgentAccessHarness(t)
			tt.command(t, h)
			// The address is bound, as the application's fixed port would be.
			h.listen.mu.Lock()
			h.listen.err = errors.New("address already in use")
			h.listen.mu.Unlock()
			before := h.controller.Snapshot()
			publications := len(h.publications())
			saves := len(h.settings.saves)

			h.controller.Restore(t.Context())

			assert.Equal(t, tt.running, h.listening())
			assert.Equal(t, before, h.controller.Snapshot(), "the status stays as the command left it")
			assert.Len(t, h.publications(), publications, "nothing is published")
			assert.Len(t, h.settings.saves, saves, "the GM's choice stays saved")
			assert.Empty(t, h.accessLog.events(recordAgentAccessListenFailed))
		})
	}
}

// TestAppStartupRestoreWaitingOnTheSecureStoreBlocksNeitherStartNorQuit
// covers FR-060 on the real App: the startup restore of agent access waits
// on the operating system's secure-store prompt outside App.Start, so the
// Overseer becomes ready at once, and quitting while the prompt is open
// stops within the agent's 2 s share. The restore, once the prompt is
// answered, finds its context ended and access stopped: it leaves no
// listener running and reports no failure, because quitting is not one.
func TestAppStartupRestoreWaitingOnTheSecureStoreBlocksNeitherStartNorQuit(t *testing.T) {
	keys := newBlockingAgentKeyStore()
	release := sync.OnceFunc(func() { close(keys.release) })
	h := newAgentAccessHarness(t, withAgentBlockingKeys(keys))
	t.Cleanup(release)
	key, err := mcp.GenerateKey()
	require.NoError(t, err)
	require.NoError(t, h.keys.Replace(t.Context(), []byte(key)))
	require.NoError(t, h.settings.Save(agentAccessPreferences{
		Version: agentAccessSettingsVersion, EnabledPreference: true, KeyPresentHint: true, Revision: 1,
	}))
	keys.hold("Presence")
	player := &recordingPlayerServer{recorder: &callRecorder{}, info: domain.ServerInfo{URL: "http://127.0.0.1:3690", Port: 3690}}
	app := NewAppWithDependencies(t.Context(), AppDependencies{Player: player, AgentAccess: h.controller})

	started := make(chan error, 1)
	go func() { started <- app.Start(t.Context()) }()
	awaitSignalForAppTest(t, keys.entered, "the secure-store prompt of the startup restore")
	var startErr error
	startReturned := false
	select {
	case startErr = <-started:
		startReturned = true
	case <-time.After(time.Second):
	}
	require.True(t, startReturned, "App.Start waited on the secure-store prompt")
	require.NoError(t, startErr)
	assert.Equal(t, "ready-local", app.lifecyclePhase(), "the Overseer is ready while the prompt waits")

	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
	t.Cleanup(cancel)
	begun := time.Now()
	stopped := make(chan error, 1)
	go func() { stopped <- app.Shutdown(ctx) }()
	var stopErr error
	stopReturned := false
	select {
	case stopErr = <-stopped:
		stopReturned = true
	case <-time.After(agentStopBudget + time.Second):
	}
	require.True(t, stopReturned, "App.Shutdown waited on the secure-store prompt")
	require.NoError(t, stopErr)
	assert.Less(t, time.Since(begun), agentStopBudget, "quitting stays within the agent's 2 s share")

	release()
	require.Eventually(t, func() bool {
		// The restore holds the command lock until it returns.
		if !h.controller.commandMu.TryLock() {
			return false
		}
		h.controller.commandMu.Unlock()
		return true
	}, 5*time.Second, 10*time.Millisecond, "the restore returns once the prompt is answered")
	assert.False(t, h.listening(), "a restore that ends after shutdown starts no listener")
	assert.Empty(t, h.failedPublications(), "quitting is not a restore failure")
	assert.Empty(t, h.accessLog.events(recordAgentAccessListenFailed), "quitting is not a restore failure")
	assert.NotEqual(t, agentAccessFailed, h.controller.Snapshot().State)
	if bound := h.listen.boundAddress(); bound != "" {
		connection, dialErr := net.DialTimeout("tcp", bound, time.Second)
		if dialErr == nil {
			_ = connection.Close()
		}
		assert.Error(t, dialErr, "nothing accepts connections on %s", bound)
	}
}

func TestAgentAccessLastRequestEventsAreThrottledToOnePerSecond(t *testing.T) {
	clock := newAgentManualClock()
	h := newAgentAccessHarness(t, withAgentClock(clock))
	h.controller.Restore(t.Context())
	key := commandKey(t, h.enable(t).ConnectionCommand)
	client := h.client(t, key)
	before := len(h.publications())

	for range 5 {
		status, _ := client.call(t, "tools/list", nil, nil)
		require.Equal(t, http.StatusOK, status)
	}
	burst := h.publications()[before:]
	require.Len(t, burst, 1, "a burst of requests publishes once")
	assert.Equal(t, clock.Now(), burst[0].LastRequest)
	assert.Equal(t, "claude-code 2.1.400", burst[0].LastClient)
	revision := h.controller.Snapshot().Revision
	assert.Equal(t, revision, burst[0].Revision, "a last-request update keeps the revision")

	clock.Advance(500 * time.Millisecond)
	status, _ := client.call(t, "tools/list", nil, nil)
	require.Equal(t, http.StatusOK, status)
	assert.Len(t, h.publications()[before:], 1, "the trailing update waits for the second to pass")
	clock.Advance(500 * time.Millisecond)
	trailing := h.publications()[before:]
	require.Len(t, trailing, 2)
	assert.Equal(t, clock.Now().Add(-500*time.Millisecond), trailing[1].LastRequest)
}

func TestAgentAccessWaitingConfirmationCountAdvancesTheRevision(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	before := h.controller.Snapshot().Revision
	published := len(h.publications())

	h.controller.setWaitingConfirmations(2)
	snapshot := h.controller.Snapshot()
	assert.Equal(t, 2, snapshot.WaitingConfirmations)
	assert.Equal(t, before+1, snapshot.Revision)
	require.Len(t, h.publications(), published+1)
	h.controller.setWaitingConfirmations(2)
	assert.Equal(t, before+1, h.controller.Snapshot().Revision, "an unchanged count changes nothing")
	assert.Len(t, h.publications(), published+1)
}

// recordingConfirmationEvents keeps every agent-confirmations event.
type recordingConfirmationEvents struct {
	mu     sync.Mutex
	events []AgentConfirmationsEvent
}

func (r *recordingConfirmationEvents) publish(event AgentConfirmationsEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *recordingConfirmationEvents) all() []AgentConfirmationsEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

// TestAgentCardSinkPublishesTheCardsAndTheWaitingCount covers T076: every
// change of the Overseer cards publishes agent-confirmations with a newer
// revision and sets the panel's waiting-confirmation count.
func TestAgentCardSinkPublishesTheCardsAndTheWaitingCount(t *testing.T) {
	h := newAgentAccessHarness(t)
	h.controller.Restore(t.Context())
	events := &recordingConfirmationEvents{}
	sink := &agentCardSink{}
	sink.PublishCards([]agent.Card{{ConfirmationID: "c_early"}})
	sink.bind(events.publish, h.controller.setWaitingConfirmations)
	created := time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)
	description := &agentv1.ConfirmationDescription{Title: "Claude просит подтвердить", Effects: []string{"Начать трансляцию"}}

	sink.PublishCards([]agent.Card{
		{ConfirmationID: "c_one", Description: description, CreatedAt: created},
		{ConfirmationID: "c_two", Description: description, CreatedAt: created.Add(time.Second)},
	})
	assert.Equal(t, 2, h.controller.Snapshot().WaitingConfirmations)
	sink.PublishCards(nil)

	published := events.all()
	require.Len(t, published, 2, "a publication before bind is dropped")
	assert.Equal(t, []string{"c_one", "c_two"}, []string{published[0].Cards[0].ConfirmationID, published[0].Cards[1].ConfirmationID})
	assert.Equal(t, []string{"Начать трансляцию"}, published[0].Cards[0].Description.Effects)
	assert.Equal(t, created.UnixMilli(), published[0].Cards[0].CreatedUnixMs)
	assert.Empty(t, published[1].Cards)
	assert.Greater(t, published[1].Revision, published[0].Revision, "every event is newer than the last")
	assert.Zero(t, h.controller.Snapshot().WaitingConfirmations)
}

// TestAgentAccessDisableEndsTheOverseerCards covers FR-037 on the card path:
// a confirmation for a client without dialogs shows a card, and disabling
// access withdraws it and clears the card and the count.
func TestAgentAccessDisableEndsTheOverseerCards(t *testing.T) {
	events := &recordingConfirmationEvents{}
	sink := &agentCardSink{}
	h := newAgentAccessHarness(t, withAgentCards(sink))
	sink.bind(events.publish, h.controller.setWaitingConfirmations)
	h.register(t, "perform_live_action", func(context.Context, *agent.Call) (agent.Reply, error) {
		return agent.NeedConfirmation(agent.Confirmation{
			Headline: "Начать трансляцию",
			Apply: func(context.Context, agent.Snapshot) (proto.Message, error) {
				return &agentv1.LiveActionResult{}, nil
			},
		}), nil
	})
	h.enable(t)

	result, err := h.service.CallTool(t.Context(), agent.ToolCall{
		Tool: "perform_live_action", Arguments: json.RawMessage(`{"startBroadcast":{}}`),
		Capabilities: agent.Capabilities{Tasks: true},
	})
	require.NoError(t, err)
	require.NotNil(t, result.Task)
	require.Len(t, events.all(), 1)
	assert.Equal(t, []string{"Начать трансляцию"}, events.all()[0].Cards[0].Description.Effects)
	assert.Equal(t, 1, h.controller.Snapshot().WaitingConfirmations)

	disabled := h.controller.Disable(t.Context(), h.controller.Snapshot().Revision)
	require.True(t, disabled.OK)

	published := events.all()
	assert.Empty(t, published[len(published)-1].Cards, "the withdrawn card disappears")
	assert.Zero(t, h.controller.Snapshot().WaitingConfirmations)
}

func TestAgentAccessAcceptsOnlyAFixedLoopbackAddress(t *testing.T) {
	t.Parallel()

	for _, address := range []string{"127.0.0.1:3691", "127.0.0.2:4000"} {
		_, err := newAgentAccessController(agentAccessConfig{
			Address: address, Settings: &memoryAgentAccessSettings{}, Keys: &fakeAgentKeyStore{},
			Service: agent.NewService(agent.Options{Overseer: agentTestOverseer{}}), Verifier: &mcp.AccessVerifier{},
			NewEndpoint: func(mcp.Callbacks) (agentEndpoint, error) { return nil, errors.New("unused") },
		})
		require.ErrorContains(t, err, "unused", "%s is a valid loopback address", address)
	}
	for _, address := range []string{
		"0.0.0.0:3691", "[::]:3691", "[::1]:3691", "192.168.1.10:3691", "localhost:3691", "127.0.0.1:0", "127.0.0.1", "", "127.0.0.1:99999",
	} {
		_, err := newAgentAccessController(agentAccessConfig{
			Address: address, Settings: &memoryAgentAccessSettings{}, Keys: &fakeAgentKeyStore{},
			Service: agent.NewService(agent.Options{Overseer: agentTestOverseer{}}), Verifier: &mcp.AccessVerifier{},
			NewEndpoint: func(mcp.Callbacks) (agentEndpoint, error) {
				t.Errorf("%q must be refused before the endpoint is built", address)
				return nil, errors.New("unexpected")
			},
		})
		require.Error(t, err, "%q is not a fixed loopback address", address)
	}
}
