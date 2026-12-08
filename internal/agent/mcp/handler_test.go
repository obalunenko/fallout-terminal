package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/obalunenko/Fallout-Terminal/v2/internal/agent"
	agentv1 "github.com/obalunenko/Fallout-Terminal/v2/internal/gen/fallout/terminal/agent/v1"
)

func statusTool(context.Context, *agent.Call) (agent.Reply, error) {
	return agent.Immediate(&agentv1.StatusResult{ApplicationVersion: harnessVersion, SessionOpen: true}), nil
}

func TestServeHTTPRefusesBeforeDispatch(t *testing.T) {
	h := newHarness(t, func(cfg *Config) { cfg.MaxBodyBytes = 2048 })
	h.register(t, "get_status", statusTool)
	discover := h.rpcBody(t, 1, "server/discover", nil, capsNone)
	callStatus := h.rpcBody(t, 2, "tools/call", map[string]any{"name": "get_status"}, capsNone)

	tests := []struct {
		name string
		// body defaults to discover.
		body   string
		mutate func(*http.Request)
		status int
		// code is the JSON-RPC error code, or 0 for a reply with no body.
		code int
		// wantID is true when the error must echo the request ID.
		wantID bool
	}{
		{name: "other path", mutate: func(r *http.Request) { r.URL.Path = "/other" }, status: http.StatusNotFound},
		{name: "GET", mutate: func(r *http.Request) { r.Method = http.MethodGet }, status: http.StatusMethodNotAllowed},
		{name: "DELETE", mutate: func(r *http.Request) { r.Method = http.MethodDelete }, status: http.StatusMethodNotAllowed},
		{name: "foreign Host", mutate: func(r *http.Request) { r.Host = "localhost" + h.address[strings.LastIndex(h.address, ":"):] }, status: http.StatusMisdirectedRequest, code: codeInvalidRequest},
		{
			name: "foreign Host wins over every later check",
			mutate: func(r *http.Request) {
				r.Host = "example.com"
				r.Header.Set("Origin", "https://example.com")
				r.Header.Del("Authorization")
			},
			status: http.StatusMisdirectedRequest, code: codeInvalidRequest,
		},
		{name: "any Origin", mutate: func(r *http.Request) { r.Header.Set("Origin", "http://127.0.0.1") }, status: http.StatusForbidden, code: codeInvalidRequest},
		{name: "empty Origin", mutate: func(r *http.Request) { r.Header["Origin"] = []string{""} }, status: http.StatusForbidden, code: codeInvalidRequest},
		{name: "missing key", mutate: func(r *http.Request) { r.Header.Del("Authorization") }, status: http.StatusUnauthorized, code: codeInvalidRequest},
		{name: "wrong key", mutate: func(r *http.Request) { r.Header.Set("Authorization", "Bearer ftk_wrong") }, status: http.StatusUnauthorized, code: codeInvalidRequest},
		{
			name: "missing key wins over a bad content type",
			mutate: func(r *http.Request) {
				r.Header.Del("Authorization")
				r.Header.Set("Content-Type", "text/plain")
			},
			status: http.StatusUnauthorized, code: codeInvalidRequest,
		},
		{name: "content type", mutate: func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, status: http.StatusUnsupportedMediaType, code: codeInvalidRequest},
		{name: "content type with charset", mutate: func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") }, status: http.StatusOK},
		{name: "body too large", body: `{"pad":"` + strings.Repeat("x", 4096) + `"}`, status: http.StatusRequestEntityTooLarge, code: codeInvalidRequest},
		{name: "Accept without SSE", mutate: func(r *http.Request) { r.Header.Set("Accept", "application/json") }, status: http.StatusNotAcceptable, code: codeInvalidRequest},
		{
			name: "Accept split over headers",
			mutate: func(r *http.Request) {
				r.Header.Set("Accept", "application/json")
				r.Header.Add("Accept", "text/event-stream;q=0.9")
			},
			status: http.StatusOK,
		},
		{name: "missing protocol version", mutate: func(r *http.Request) { r.Header.Del(headerProtocolVersion) }, status: http.StatusBadRequest, code: codeUnsupportedVersion, wantID: true},
		{name: "legacy protocol version", mutate: func(r *http.Request) { r.Header.Set(headerProtocolVersion, "2025-11-25") }, status: http.StatusBadRequest, code: codeUnsupportedVersion, wantID: true},
		{name: "missing Mcp-Method", mutate: func(r *http.Request) { r.Header.Del(headerMethod) }, status: http.StatusBadRequest, code: codeHeaderMismatch, wantID: true},
		{name: "Mcp-Method mismatch", mutate: func(r *http.Request) { r.Header.Set(headerMethod, "tools/list") }, status: http.StatusBadRequest, code: codeHeaderMismatch, wantID: true},
		{name: "missing Mcp-Name", body: callStatus, mutate: func(r *http.Request) { r.Header.Del(headerName) }, status: http.StatusBadRequest, code: codeHeaderMismatch, wantID: true},
		{name: "Mcp-Name mismatch", body: callStatus, mutate: func(r *http.Request) { r.Header.Set(headerName, "get_terminal") }, status: http.StatusBadRequest, code: codeHeaderMismatch, wantID: true},
		{
			name: "Mcp-Name in Base64 form",
			body: callStatus,
			mutate: func(r *http.Request) {
				r.Header.Set(headerName, "=?base64?"+base64.StdEncoding.EncodeToString([]byte("get_status"))+"?=")
			},
			status: http.StatusOK,
		},
		{
			name:   "body protocol version mismatch",
			body:   strings.Replace(discover, `"`+ProtocolVersion+`"`, `"2025-11-25"`, 1),
			status: http.StatusBadRequest, code: codeHeaderMismatch, wantID: true,
		},
		{name: "not JSON", body: `{"jsonrpc":`, status: http.StatusBadRequest, code: codeParseError},
		{name: "batch", body: `[` + discover + `]`, status: http.StatusBadRequest, code: codeInvalidRequest},
		{name: "wrong jsonrpc", body: strings.Replace(discover, `"jsonrpc":"2.0"`, `"jsonrpc":"1.0"`, 1), status: http.StatusBadRequest, code: codeInvalidRequest, wantID: true},
		{name: "null id", body: `{"jsonrpc":"2.0","id":null,"method":"server/discover","params":{}}`, status: http.StatusBadRequest, code: codeInvalidRequest},
		{name: "fractional id", body: `{"jsonrpc":"2.0","id":1.5,"method":"server/discover","params":{}}`, status: http.StatusBadRequest, code: codeInvalidRequest},
		{name: "params not an object", body: `{"jsonrpc":"2.0","id":7,"method":"server/discover","params":[1]}`, status: http.StatusBadRequest, code: codeInvalidRequest, wantID: true},
		{name: "a response", body: `{"jsonrpc":"2.0","id":7,"method":"server/discover","result":{}}`, status: http.StatusBadRequest, code: codeInvalidRequest, wantID: true},
		{name: "unknown method", body: h.rpcBody(t, 3, "initialize", nil, capsNone), status: http.StatusNotFound, code: codeMethodNotFound, wantID: true},
		{name: "prompts are not served", body: h.rpcBody(t, 3, "prompts/list", nil, capsNone), status: http.StatusNotFound, code: codeMethodNotFound, wantID: true},
		{name: "missing _meta", body: `{"jsonrpc":"2.0","id":7,"method":"server/discover","params":{}}`, status: http.StatusBadRequest, code: codeInvalidParams, wantID: true},
		{
			name:   "missing client capabilities",
			body:   `{"jsonrpc":"2.0","id":7,"method":"server/discover","params":{"_meta":{"` + metaProtocolVersion + `":"` + ProtocolVersion + `"}}}`,
			status: http.StatusBadRequest, code: codeInvalidParams, wantID: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := tt.body
			if body == "" {
				body = discover
			}
			req := h.rawRequest(t, body)
			if tt.mutate != nil {
				tt.mutate(req)
			}
			checkDispatchRefusalReply(t, h.do(t, req), tt.status, tt.code, tt.wantID)
		})
	}
}

// checkDispatchRefusalReply checks a reply of TestServeHTTPRefusesBeforeDispatch.
// A status of 200 wants a result, and a code of 0 wants status with no body.
// Any other code wants that JSON-RPC error with status, echoing the request
// ID when wantID is set, and naming the supported protocol versions when the
// version is unsupported.
func checkDispatchRefusalReply(t *testing.T, got reply, status, code int, wantID bool) {
	t.Helper()
	if status == http.StatusOK {
		got.result(t)
		return
	}
	if code == 0 {
		if got.status != status || len(got.body) != 0 {
			t.Fatalf("reply = %d %q, want %d with no body", got.status, got.body, status)
		}
		return
	}
	errObj := got.rpcError(t, status, code)
	_, hasID := got.json(t)["id"]
	if hasID != wantID {
		t.Errorf("reply %s: has id = %v, want %v", got.body, hasID, wantID)
	}
	if code == codeUnsupportedVersion {
		if supported := errObj["data"].(map[string]any)["supported"]; !equalJSON(supported, []string{ProtocolVersion}) {
			t.Errorf("data.supported = %v, want [%s]", supported, ProtocolVersion)
		}
	}
}

// An oversized body is refused before dispatch, whether it declares its
// length or streams it, with a message that names the limit and nothing about
// the key (FR-022).
func TestOversizedBodyNamesTheLimit(t *testing.T) {
	tests := map[string]struct {
		maxBodyBytes int64
		want         string
	}{
		"the default limit": {want: "Request body exceeds 4 MiB (requestBody)"},
		"a limit in KiB":    {maxBodyBytes: 2048, want: "Request body exceeds 2 KiB (requestBody)"},
		"a limit in bytes":  {maxBodyBytes: 1000, want: "Request body exceeds 1000 bytes (requestBody)"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(cfg *Config) { cfg.MaxBodyBytes = tt.maxBodyBytes })
			limit := tt.maxBodyBytes
			if limit == 0 {
				limit = defaultMaxBodyBytes
			}
			body := `{"pad":"` + strings.Repeat("x", int(limit)) + `"}`
			for _, streamed := range []bool{false, true} {
				checkOversizedBodyRefusal(t, h, body, streamed, tt.want)
			}
		})
	}
}

// checkOversizedBodyRefusal sends body, streamed or with its length declared,
// and checks that the 413 refusal says want and mentions no key.
func checkOversizedBodyRefusal(t *testing.T, h *harness, body string, streamed bool, want string) {
	t.Helper()
	req := h.rawRequest(t, body)
	if streamed {
		req.ContentLength = -1
	}
	got := h.do(t, req)
	errObj := got.rpcError(t, http.StatusRequestEntityTooLarge, codeInvalidRequest)
	if errObj["message"] != want {
		t.Errorf("streamed=%v: message = %q, want %q", streamed, errObj["message"], want)
	}
	if strings.Contains(string(got.body), "ftk_") || strings.Contains(string(got.body), h.key) {
		t.Errorf("streamed=%v: 413 body %s mentions a key", streamed, got.body)
	}
}

func TestServeHTTPAllowsOnlyPost(t *testing.T) {
	h := newHarness(t)
	req := h.rawRequest(t, "")
	req.Method = http.MethodGet
	got := h.do(t, req)
	if got.status != http.StatusMethodNotAllowed || got.header.Get("Allow") != http.MethodPost {
		t.Errorf("GET = %d with Allow %q, want 405 with Allow POST", got.status, got.header.Get("Allow"))
	}
}

// Third code review (FR-056): a body the client stops sending, as when
// Claude Code cancels a call while it uploads, is answered 400 but is not
// logged as a refusal of the call: the endpoint refused nothing.
func TestServeHTTPLogsNoRefusalForABodyTheClientStopsSending(t *testing.T) {
	h := newHarness(t)
	req := h.request(t, "tools/call", map[string]any{"name": "perform_live_action", "arguments": map[string]any{}}, capsNone)
	conn, err := net.Dial("tcp", h.address)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	var head strings.Builder
	fmt.Fprintf(&head, "POST %s HTTP/1.1\r\nHost: %s\r\nContent-Length: 1000\r\n", req.URL.RequestURI(), req.URL.Host)
	for name, values := range req.Header {
		for _, value := range values {
			fmt.Fprintf(&head, "%s: %s\r\n", name, value)
		}
	}
	head.WriteString("\r\n{\"jsonrpc\":")
	_, err = conn.Write([]byte(head.String()))
	require.NoError(t, err)
	require.NoError(t, conn.(*net.TCPConn).CloseWrite())

	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)

	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Empty(t, h.sink.events("agent.request"), "a dropped upload is no refused call")
	assert.Empty(t, h.sink.events("agent.outcome"))
}

// T210 and T216 (spec Edge Case «A request comes from a web page or without
// a key … the refusal is logged», FR-004, FR-056): a browser's GET or CORS
// preflight is refused and logged like its POST, not answered with 405: with
// 403 when it carries Origin, and with 401 when it carries neither Origin
// nor the key.
func TestServeHTTPRefusesAndLogsABrowsersGetOrPreflight(t *testing.T) {
	tests := []struct {
		name, method, origin string
		status               int
		category             string
	}{
		{name: "GET with Origin", method: http.MethodGet, origin: "http://localhost:5173", status: http.StatusForbidden, category: categoryOrigin},
		{name: "preflight", method: http.MethodOptions, origin: "http://localhost:5173", status: http.StatusForbidden, category: categoryOrigin},
		{name: "GET without Origin or key", method: http.MethodGet, status: http.StatusUnauthorized, category: categoryKey},
		{name: "DELETE without Origin or key", method: http.MethodDelete, status: http.StatusUnauthorized, category: categoryKey},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			req := h.rawRequest(t, "")
			req.Method = tt.method
			req.Header.Del("Authorization")
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}
			if tt.method == http.MethodOptions {
				req.Header.Set("Access-Control-Request-Method", http.MethodPost)
			}

			h.do(t, req).rpcError(t, tt.status, codeInvalidRequest)

			got := h.sink.events(recordAuthRefused)
			if len(got) != 1 || got[0].fields["category"] != tt.category {
				t.Errorf("refusal records = %v, want one %s", got, tt.category)
			}
		})
	}
}

func TestKeyRefusalsAreGeneric(t *testing.T) {
	h := newHarness(t)
	presented := "Bearer " + mustGenerateKey(t)
	var bodies []string
	for _, authorization := range []string{"", presented, "Basic " + h.key} {
		req := h.request(t, "server/discover", nil, capsNone)
		req.Header.Set("Authorization", authorization)
		got := h.do(t, req)
		got.rpcError(t, http.StatusUnauthorized, codeInvalidRequest)
		if strings.Contains(string(got.body), "ftk_") {
			t.Errorf("401 body %s mentions a key", got.body)
		}
		if got.header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("WWW-Authenticate = %q, want a bare Bearer challenge", got.header.Get("WWW-Authenticate"))
		}
		bodies = append(bodies, string(got.body))
	}
	if bodies[0] != bodies[1] || bodies[1] != bodies[2] {
		t.Errorf("401 bodies differ: %q", bodies)
	}
}

func TestRefusalsAreLoggedOncePerCategoryPerMinute(t *testing.T) {
	h := newHarness(t)
	refuse := func(mutate func(*http.Request)) {
		req := h.request(t, "server/discover", nil, capsNone)
		mutate(req)
		_ = h.do(t, req)
	}
	noKey := func(r *http.Request) { r.Header.Del("Authorization") }
	withOrigin := func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }
	badHost := func(r *http.Request) { r.Host = "evil.example" }

	refuse(noKey)
	refuse(noKey)
	refuse(withOrigin)
	refuse(badHost)
	refuse(badHost)
	h.clock.Advance(59 * time.Second)
	refuse(noKey)
	h.clock.Advance(time.Second)
	refuse(noKey)

	var categories []string
	for _, entry := range h.sink.events(recordAuthRefused) {
		assert.ElementsMatch(t, []string{"category", "source"}, slices.Collect(maps.Keys(entry.fields)), "only the category and source")
		categories = append(categories, entry.fields["category"].(string))
	}
	want := []string{categoryKey, categoryOrigin, categoryHost, categoryKey}
	if diff := cmp.Diff(want, categories); diff != "" {
		t.Errorf("refusal categories (-want +got):\n%s", diff)
	}
}

// T156 (contracts/mcp-endpoint.md § Logging, docs/runtime-logs.md): the
// adapter's agent.connection.* and agent.auth.refused records carry
// source: claude, like the agent service's records.
func TestAdapterRecordsCarryTheClaudeSource(t *testing.T) {
	h := newHarness(t)
	stream := h.openStream(t, 1, nil, capsNone)
	stream.next(t)
	h.waitStreams(t, 1)
	_ = stream.resp.Body.Close()
	h.waitStreams(t, 0)
	refused := h.request(t, "server/discover", nil, capsNone)
	refused.Header.Del("Authorization")
	h.do(t, refused).rpcError(t, http.StatusUnauthorized, codeInvalidRequest)

	for _, event := range []string{recordConnectionOpened, recordConnectionClosed, recordAuthRefused} {
		records := h.sink.events(event)
		require.Len(t, records, 1, event)
		assert.Equal(t, "claude", records[0].fields["source"], "%s %v", event, records[0].fields)
	}
}

func TestServeHTTPInFlightLimit(t *testing.T) {
	h := newHarness(t, func(cfg *Config) { cfg.MaxInFlight = 1 })
	entered := make(chan struct{})
	release := make(chan struct{})
	h.register(t, "get_status", func(context.Context, *agent.Call) (agent.Reply, error) {
		close(entered)
		<-release
		return statusTool(context.Background(), nil)
	})

	done := make(chan reply, 1)
	req := h.request(t, "tools/call", map[string]any{"name": "get_status"}, capsNone)
	go func() {
		resp, err := h.client.Do(req)
		if err != nil {
			done <- reply{}
			return
		}
		_ = resp.Body.Close()
		done <- reply{status: resp.StatusCode}
	}()
	waitFor(t, entered, "the blocking tool")

	h.call(t, "server/discover", nil, capsNone).rpcError(t, http.StatusServiceUnavailable, codeInvalidRequest)
	if got := h.sink.events(recordAuthRefused); len(got) != 1 || got[0].fields["category"] != categoryInFlight {
		t.Errorf("refusal records = %v, want one in_flight", got)
	}

	close(release)
	if got := waitFor(t, done, "the blocked call"); got.status != http.StatusOK {
		t.Fatalf("blocked call = %d, want 200", got.status)
	}
	h.call(t, "server/discover", nil, capsNone).result(t)
}

func TestNotificationsAreAccepted(t *testing.T) {
	h := newHarness(t)
	for _, body := range []string{
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"nobody"}}`,
	} {
		got := h.do(t, h.rawRequest(t, body))
		if got.status != http.StatusAccepted || len(got.body) != 0 {
			t.Errorf("notification %s = %d %q, want 202 with no body", body, got.status, got.body)
		}
	}
	if got := h.observedRequests(); len(got) != 0 {
		t.Errorf("OnRequest saw %d notifications, want none", len(got))
	}
}

func TestCancelledNotificationCancelsTheRequest(t *testing.T) {
	for _, id := range []any{41, "call-41"} {
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			h := newHarness(t)
			entered := make(chan struct{})
			cancelled := make(chan struct{})
			h.register(t, "get_status", func(ctx context.Context, _ *agent.Call) (agent.Reply, error) {
				close(entered)
				<-ctx.Done()
				close(cancelled)
				return agent.Reply{}, ctx.Err()
			})
			req := h.rawRequest(t, h.rpcBody(t, id, "tools/call", map[string]any{"name": "get_status"}, capsNone))
			var wg sync.WaitGroup
			wg.Go(func() {
				if resp, err := h.client.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			})
			t.Cleanup(wg.Wait)
			waitFor(t, entered, "the blocking tool")

			requestID, _ := json.Marshal(id)
			got := h.do(t, h.rawRequest(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":`+string(requestID)+`,"reason":"user"}}`))
			if got.status != http.StatusAccepted {
				t.Fatalf("notifications/cancelled = %d, want 202", got.status)
			}
			waitFor(t, cancelled, "the request to be cancelled")
		})
	}
}

// TestCancelledNotificationNeverEndsAListenStream covers FR-010 on the
// stateless endpoint: nothing tells two clients apart, and both number
// their requests alike, so one client's tools/call and another's listen
// stream share ID 7. A notifications/cancelled for 7 ends the call, while
// the stream, which a client ends by closing its connection, stays open.
func TestCancelledNotificationNeverEndsAListenStream(t *testing.T) {
	h := newHarness(t)
	stream := h.openStream(t, 7, nil, capsNone)
	stream.next(t)
	h.waitStreams(t, 1)
	entered := make(chan struct{})
	cancelled := make(chan struct{})
	h.register(t, "get_status", func(ctx context.Context, _ *agent.Call) (agent.Reply, error) {
		close(entered)
		<-ctx.Done()
		close(cancelled)
		return agent.Reply{}, ctx.Err()
	})
	req := h.rawRequest(t, h.rpcBody(t, 7, "tools/call", map[string]any{"name": "get_status"}, capsNone))
	var wg sync.WaitGroup
	wg.Go(func() {
		if resp, err := h.client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	})
	t.Cleanup(wg.Wait)
	waitFor(t, entered, "the blocking tool")

	got := h.do(t, h.rawRequest(t, `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7,"reason":"user"}}`))
	if got.status != http.StatusAccepted {
		t.Fatalf("notifications/cancelled = %d, want 202", got.status)
	}
	waitFor(t, cancelled, "the tool call to be cancelled")

	h.clock.Advance(keepAliveInterval)
	if comment, data := stream.next(t); comment == "" || data != nil {
		t.Fatalf("after the cancellation: comment %q, data %v; want the stream's keep-alive", comment, data)
	}
	if closed := h.sink.events(recordConnectionClosed); len(closed) != 0 {
		t.Errorf("agent.connection.closed records = %v, want none", closed)
	}
}

func TestOnRequestReportsClientInfo(t *testing.T) {
	h := newHarness(t)
	h.call(t, "server/discover", nil, capsNone).result(t)
	h.clock.Advance(time.Minute)
	body := `{"jsonrpc":"2.0","id":"x","method":"tools/list","params":{"_meta":{"` + metaProtocolVersion + `":"` + ProtocolVersion + `","` + metaClientCapabilities + `":{},"` + metaClientInfo + `":"not an object"}}}`
	h.do(t, h.rawRequest(t, body)).result(t)

	want := []observedRequest{
		{client: agent.ClientInfo{Name: "claude-code", Version: "2.1.400"}, at: harnessStart},
		{at: harnessStart.Add(time.Minute)},
	}
	if diff := cmp.Diff(want, h.observedRequests(), cmp.AllowUnexported(observedRequest{})); diff != "" {
		t.Errorf("OnRequest calls (-want +got):\n%s", diff)
	}
}

func TestNewHandlerRequiresItsDependencies(t *testing.T) {
	h := newHarness(t)
	valid := Deps{Service: h.service, Verifier: &AccessVerifier{}, Playbooks: h.manifest}
	tests := []struct {
		name string
		cfg  Config
		deps Deps
	}{
		{name: "no address", deps: valid},
		{name: "no service", cfg: Config{Address: h.address}, deps: Deps{Verifier: valid.Verifier, Playbooks: valid.Playbooks}},
		{name: "no verifier", cfg: Config{Address: h.address}, deps: Deps{Service: valid.Service, Playbooks: valid.Playbooks}},
		{name: "no playbooks", cfg: Config{Address: h.address}, deps: Deps{Service: valid.Service, Verifier: valid.Verifier}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewHandler(tt.cfg, tt.deps, Callbacks{}); err == nil {
				t.Error("NewHandler() error = nil, want an error")
			}
		})
	}
}
