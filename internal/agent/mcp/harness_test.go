package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent/playbooks"
	"github.com/obalunenko/Fallout-Terminal/v2/internal/domain"
	privatev1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/private/v1"
)

const harnessVersion = "2.7.0"

// harnessStart is the fake clock's initial reading.
var harnessStart = time.Date(2026, time.November, 30, 21, 32, 0, 0, time.UTC)

// Client capabilities a test request can declare.
var (
	capsNone        = map[string]any{}
	capsSkills      = map[string]any{"extensions": map[string]any{extensionSkills: map[string]any{}}}
	capsTasks       = map[string]any{"extensions": map[string]any{extensionTasks: map[string]any{}}}
	capsElicitation = map[string]any{"elicitation": map[string]any{}}
	capsBoth        = map[string]any{"extensions": map[string]any{extensionTasks: map[string]any{}}, "elicitation": map[string]any{"form": map[string]any{}}}
)

// manualClock is an agent.Clock that moves only when Advance is called.
// Due callbacks run on the caller's goroutine, so tests never wait on real
// time.
type manualClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*manualTimer
}

type manualTimer struct {
	at   time.Time
	f    func()
	done bool
}

func newManualClock() *manualClock {
	return &manualClock{now: harnessStart}
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *manualClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	timer := &manualTimer{at: c.now.Add(d), f: f}
	c.timers = append(c.timers, timer)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		if timer.done {
			return false
		}
		timer.done = true
		return true
	}
}

// Advance moves the clock by d and runs every callback that falls due, in
// due order, including callbacks armed by earlier ones.
func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	target := c.now.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		var next *manualTimer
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

// stubOverseer serves a fixed snapshot.
type stubOverseer struct {
	mu       sync.Mutex
	snapshot agent.Snapshot
}

func (o *stubOverseer) CheckSession() agent.SessionCheck {
	return agent.SessionCheck{}
}

func (o *stubOverseer) Status() agent.Status {
	return agent.Status{PublicAccess: agent.PublicAccessOff}
}

func (o *stubOverseer) Snapshot() agent.Snapshot {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.snapshot
}

// The App calls below are unused by the transport tests: each answers as App
// does with no session open.

func (*stubOverseer) DescribePresentation(uint64) *privatev1.DescribePresentationResult {
	return &privatev1.DescribePresentationResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
}

func (*stubOverseer) PlayView() agent.PlayView {
	return agent.PlayView{}
}

func (*stubOverseer) PreviewFacility(*privatev1.PreviewFacilityRequest) *privatev1.PreviewFacilityResult {
	return &privatev1.PreviewFacilityResult{Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED}
}

func (*stubOverseer) InspectFacilityDependencies(
	*privatev1.InspectFacilityDependenciesRequest,
) *privatev1.InspectFacilityDependenciesResult {
	return &privatev1.InspectFacilityDependenciesResult{
		Failure: privatev1.FacilityFailureCode_FACILITY_FAILURE_CODE_RUNTIME_CONTEXT_ENDED,
	}
}

func (*stubOverseer) SaveAuthoring(_ context.Context, save agent.AuthoringSave) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: save.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) ReplaceTerminalGroups(context.Context, []domain.TerminalGroup, uint64, uint64, uint64, agent.Basis) (agent.TerminalGroupsReplacement, error) {
	return agent.TerminalGroupsReplacement{Error: "no session is open"}, nil
}

func (*stubOverseer) StartBroadcast(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) EndBroadcast(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) RequestTerminalActivation(context.Context, string) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) RequestTerminalClear(context.Context) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) ResetCommandState(context.Context, string, string, uint64) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) ResetFailedHack(context.Context, string, agent.HackTarget) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) ForceHackSuccess(context.Context, agent.HackTarget) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) SetActiveController(context.Context, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}
func (*stubOverseer) ReleaseCharacter(context.Context, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) ResolveTerminalSwitch(context.Context, string, domain.TerminalSwitchChoice) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) ResolveCommandExecution(context.Context, string, domain.CommandExecutionDecision) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) ResolveTerminalNavigation(context.Context, string, domain.TerminalNavigationDecision) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) AssignCharacter(context.Context, domain.LogicalSessionID, domain.CharacterID) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) MoveCharacter(context.Context, domain.CharacterID, domain.LogicalSessionID) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) RenameLogicalSession(context.Context, domain.LogicalSessionID, string, agent.Basis) agent.LiveResult {
	return agent.LiveResult{Error: "no session is open"}
}

func (*stubOverseer) ApplyFacilityDeviceTransition(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) ForceFacilityDeviceState(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) SetFacilityConditionActive(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) ResetFacilityDevice(_ context.Context, play agent.FacilityPlay) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: play.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) ResetScene(_ context.Context, reset agent.SceneReset) domain.FacilityOperationResult {
	return domain.FacilityOperationResult{CorrelationID: reset.CorrelationID, Failure: domain.FacilityFailureRuntimeContextEnded}
}

func (*stubOverseer) OpenSessionAt(context.Context, string, uint64) agent.SessionFile {
	return agent.SessionFile{Error: "no session is open"}
}

func (*stubOverseer) ReadSessionAt(string) agent.SessionFile {
	return agent.SessionFile{Error: "no session is open"}
}

func (*stubOverseer) CreateSessionAt(context.Context, string, string, uint64) agent.SessionFile {
	return agent.SessionFile{Error: "no session is open"}
}

func (*stubOverseer) OpenPlayerConfigAt(context.Context, string, uint64) agent.PlayerConfigFile {
	return agent.PlayerConfigFile{Error: "there is no active session"}
}

func (*stubOverseer) CreatePlayerConfigAt(context.Context, string, string, uint64) agent.PlayerConfigFile {
	return agent.PlayerConfigFile{Error: "there is no active session"}
}

func (*stubOverseer) SavedSession(context.Context) (agent.SavedSession, error) {
	return agent.SavedSession{}, errors.New("no session is open")
}

func (*stubOverseer) WriteRunCard(context.Context, string, []byte) error {
	return errors.New("no session is open")
}

func (*stubOverseer) AddCharacter(context.Context, agent.CharacterProfile, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "no session is open"}, nil
}

func (*stubOverseer) UpdateCharacter(context.Context, domain.CharacterID, agent.CharacterProfile, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "no session is open"}, nil
}

func (*stubOverseer) DeleteCharacter(context.Context, domain.CharacterID, uint64) (agent.CharacterChange, error) {
	return agent.CharacterChange{Error: "no session is open"}, nil
}

type logEntry struct {
	event  string
	fields map[string]any
}

// memorySink keeps every record it receives.
type memorySink struct {
	mu      sync.Mutex
	entries []logEntry
}

func (s *memorySink) Log(_ context.Context, event string, fields map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, logEntry{event: event, fields: fields})
}

func (s *memorySink) events(event string) []logEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []logEntry
	for _, entry := range s.entries {
		if entry.event == event {
			matched = append(matched, entry)
		}
	}
	return matched
}

type observedRequest struct {
	client agent.ClientInfo
	at     time.Time
}

// harness runs a Handler on a loopback httptest server with a real
// agent.Service, fake ports, and a manual clock.
type harness struct {
	clock    *manualClock
	sink     *memorySink
	service  *agent.Service
	manifest *playbooks.Manifest
	handler  *Handler
	key      string
	address  string
	url      string
	client   *http.Client
	nextID   atomic.Int64

	mu       sync.Mutex
	requests []observedRequest
	// streamCounts receives every OnStreamsChanged value.
	streamCounts chan int
}

// newHarness starts a server. configure may adjust the Config before the
// Handler is built; register the tool handlers on h.service before calls.
func newHarness(t *testing.T, configure ...func(*Config)) *harness {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	h := &harness{
		clock:        newManualClock(),
		sink:         &memorySink{},
		address:      listener.Addr().String(),
		streamCounts: make(chan int, 256),
	}
	h.service = agent.NewService(agent.Options{
		Overseer: &stubOverseer{snapshot: agent.Snapshot{SessionRevision: 3, AuthoringRevision: 5}},
		Clock:    h.clock,
		Log:      h.sink,
	})
	t.Cleanup(h.service.Operations().ClearAll)
	h.manifest, err = playbooks.New(harnessVersion)
	if err != nil {
		t.Fatalf("playbooks.New: %v", err)
	}
	verifier := &AccessVerifier{}
	h.key = mustGenerateKey(t)
	mustSetKey(t, verifier, h.key)

	cfg := Config{Address: h.address, ApplicationVersion: harnessVersion}
	for _, apply := range configure {
		apply(&cfg)
	}
	h.handler, err = NewHandler(cfg,
		Deps{Service: h.service, Verifier: verifier, Playbooks: h.manifest, Log: h.sink, Clock: h.clock},
		Callbacks{
			OnRequest: func(client agent.ClientInfo, at time.Time) {
				h.mu.Lock()
				defer h.mu.Unlock()
				h.requests = append(h.requests, observedRequest{client: client, at: at})
			},
			OnStreamsChanged: func(open int) { h.streamCounts <- open },
		})
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	server := httptest.NewUnstartedServer(h.handler)
	_ = server.Listener.Close()
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	// Cleanups run last-in first-out: streams end before the server waits
	// for its requests.
	t.Cleanup(h.handler.CloseAll)
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	h.client = &http.Client{Transport: transport}
	h.url = server.URL + EndpointPath
	return h
}

func (h *harness) register(t *testing.T, tool string, handler agent.Handler) {
	t.Helper()
	if err := h.service.Register(tool, handler); err != nil {
		t.Fatalf("Register(%q): %v", tool, err)
	}
}

func (h *harness) observedRequests() []observedRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.requests)
}

// rawRequest builds a POST with every admission header set correctly for
// body, which must carry method and, where Mcp-Name applies, its source.
func (h *harness) rawRequest(t *testing.T, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, h.url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set(headerProtocolVersion, ProtocolVersion)
	var envelope struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	// A body with a malformed member still yields the members that decode.
	_ = json.Unmarshal([]byte(body), &envelope)
	if envelope.Method != "" {
		req.Header.Set(headerMethod, envelope.Method)
		if field, ok := nameParams[envelope.Method]; ok {
			if name, ok := envelope.Params[field].(string); ok {
				req.Header.Set(headerName, name)
			}
		}
	}
	return req
}

// rpcBody returns a JSON-RPC request body with the per-request _meta.
func (h *harness) rpcBody(t *testing.T, id any, method string, params map[string]any, caps map[string]any) string {
	t.Helper()
	full := map[string]any{"_meta": map[string]any{
		metaProtocolVersion:    ProtocolVersion,
		metaClientInfo:         map[string]any{"name": "claude-code", "version": "2.1.400"},
		metaClientCapabilities: caps,
	}}
	maps.Copy(full, params)
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": full})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return string(body)
}

// request builds a correct request for method with a fresh ID.
func (h *harness) request(t *testing.T, method string, params map[string]any, caps map[string]any) *http.Request {
	t.Helper()
	return h.rawRequest(t, h.rpcBody(t, h.nextID.Add(1), method, params, caps))
}

// reply is a finished HTTP exchange.
type reply struct {
	status int
	header http.Header
	body   []byte
}

func (h *harness) do(t *testing.T, req *http.Request) reply {
	t.Helper()
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", req.Method, req.URL, err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return reply{status: resp.StatusCode, header: resp.Header, body: body}
}

// call sends a correct request and returns its reply.
func (h *harness) call(t *testing.T, method string, params map[string]any, caps map[string]any) reply {
	t.Helper()
	return h.do(t, h.request(t, method, params, caps))
}

// result checks a successful JSON response and returns its result object,
// which must carry serverInfo.
func (r reply) result(t *testing.T) map[string]any {
	t.Helper()
	msg := r.json(t)
	if r.status != http.StatusOK || msg["error"] != nil {
		t.Fatalf("reply = %d %s, want 200 with a result", r.status, r.body)
	}
	res, ok := msg["result"].(map[string]any)
	if !ok {
		t.Fatalf("reply %s has no result object", r.body)
	}
	serverInfo := dig(t, res, "_meta", metaServerInfo)
	want := map[string]any{"name": serverName, "version": harnessVersion}
	if !equalJSON(serverInfo, want) {
		t.Errorf("serverInfo = %v, want %v", serverInfo, want)
	}
	return res
}

// rpcError checks a JSON-RPC error reply and returns its error object.
func (r reply) rpcError(t *testing.T, status, code int) map[string]any {
	t.Helper()
	msg := r.json(t)
	errObj, ok := msg["error"].(map[string]any)
	if r.status != status || !ok || errObj["code"] != float64(code) {
		t.Fatalf("reply = %d %s, want %d with error code %d", r.status, r.body, status, code)
	}
	if got := r.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	return errObj
}

func (r reply) json(t *testing.T) map[string]any {
	t.Helper()
	var msg map[string]any
	if err := json.Unmarshal(r.body, &msg); err != nil {
		t.Fatalf("reply %d body %q is not a JSON object: %v", r.status, r.body, err)
	}
	return msg
}

// dig walks nested JSON objects by key.
func dig(t *testing.T, v any, keys ...string) any {
	t.Helper()
	for _, key := range keys {
		obj, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("at %q: %v is not an object", key, v)
		}
		v = obj[key]
	}
	return v
}

func equalJSON(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

// sseStream reads the events of an open listen stream.
type sseStream struct {
	resp   *http.Response
	reader *bufio.Reader
}

// openStream starts subscriptions/listen and checks that it streams.
func (h *harness) openStream(t *testing.T, id int64, params map[string]any, caps map[string]any) *sseStream {
	t.Helper()
	req := h.rawRequest(t, h.rpcBody(t, id, methodListen, params, caps))
	resp, err := h.client.Do(req)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("listen = %d %q %s, want a 200 event stream", resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	return &sseStream{resp: resp, reader: bufio.NewReader(resp.Body)}
}

// next reads one SSE block: either a comment line or a data event. It
// returns the comment text or the decoded data.
func (s *sseStream) next(t *testing.T) (comment string, data map[string]any) {
	t.Helper()
	var payload strings.Builder
	for {
		line, err := s.reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read stream: %v (partial %q)", err, line)
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case line == "" && payload.Len() > 0:
			if err := json.Unmarshal([]byte(payload.String()), &data); err != nil {
				t.Fatalf("event data %q: %v", payload.String(), err)
			}
			return "", data
		case line == "":
		case strings.HasPrefix(line, ":"):
			return strings.TrimSpace(line[1:]), nil
		case strings.HasPrefix(line, "data:"):
			payload.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
}

// expectEOF checks that the server ended the stream.
func (s *sseStream) expectEOF(t *testing.T) {
	t.Helper()
	rest, err := io.ReadAll(s.reader)
	if err != nil {
		t.Fatalf("read to end of stream: %v", err)
	}
	if len(bytes.TrimSpace(rest)) != 0 {
		t.Errorf("stream ended with %q, want nothing more", rest)
	}
}

// waitStreams waits until OnStreamsChanged reports want.
func (h *harness) waitStreams(t *testing.T, want int) {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case got := <-h.streamCounts:
			if got == want {
				return
			}
		case <-timeout:
			t.Fatalf("OnStreamsChanged never reported %d open streams", want)
		}
	}
}

// waitFor waits for ch to deliver or close.
func waitFor[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}
